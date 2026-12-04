// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build windows

package windows // import "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/operator/input/windows"

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componentstatus"
	conventions "go.opentelemetry.io/otel/semconv/v1.43.0"
	"go.uber.org/multierr"
	"go.uber.org/zap"
	"golang.org/x/sys/windows"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/operator"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/operator/helper"
)

// Input is an operator that creates entries using the windows event log api.
type Input struct {
	helper.InputOperator
	bookmark                 Bookmark
	buffer                   *Buffer
	channel                  string
	ignoreChannelErrors      bool
	query                    *string
	path                     *string
	maxReads                 int
	currentMaxReads          int
	startAt                  string
	raw                      bool
	eventDataFormat          EventDataFormat
	includeLogRecordOriginal bool
	excludeProviders         map[string]struct{}
	pollInterval             time.Duration
	waitTimeout              time.Duration
	eventDrivenScraping      bool
	// cancelEvent is a manual-reset Windows event handle signaled by Stop() to unblock
	// WaitForMultipleObjects in awaitAndReadEvents. A plain context cancellation cannot
	// interrupt a blocking Windows syscall, so this handle bridges Go's cancellation model
	// to the Windows API layer.
	cancelEvent           windows.Handle
	persister             operator.Persister
	publisherCache        publisherCache
	cancel                context.CancelFunc
	wg                    sync.WaitGroup
	subscription          Subscription
	maxEventsPerPollCycle int
	eventsReadInPollCycle int
	remote                RemoteConfig
	remoteSessionHandle   windows.Handle
	startRemoteSession    func() error
	processEvent          func(context.Context, Event) error
	host                  component.Host
}

var _ operator.HostSetter = (*Input)(nil)

// SetHost stores the component host so the operator can report fatal status
// events from background goroutines.
func (i *Input) SetHost(host component.Host) {
	i.host = host
}

// newInput creates a new Input operator.
func newInput(settings component.TelemetrySettings) *Input {
	basicConfig := helper.NewBasicConfig("windowseventlog", "input")
	basicOperator, _ := basicConfig.Build(settings)

	input := &Input{
		InputOperator: helper.InputOperator{
			WriterOperator: helper.WriterOperator{
				BasicOperator: basicOperator,
			},
		},
	}
	input.startRemoteSession = input.defaultStartRemoteSession
	return input
}

// defaultStartRemoteSession starts a remote session for reading event logs from a remote server.
func (i *Input) defaultStartRemoteSession() error {
	if i.remote.Server == "" {
		return nil
	}

	login := EvtRPCLogin{
		Server:   windows.StringToUTF16Ptr(i.remote.Server),
		User:     windows.StringToUTF16Ptr(i.remote.Username),
		Password: windows.StringToUTF16Ptr(string(i.remote.Password)),
	}
	if i.remote.Domain != "" {
		login.Domain = windows.StringToUTF16Ptr(i.remote.Domain)
	}

	sessionHandle, err := evtOpenSession(EvtRPCLoginClass, &login, 0, 0)
	if err != nil {
		return fmt.Errorf("failed to open session for server %s: %w", i.remote.Server, err)
	}
	i.remoteSessionHandle = sessionHandle
	return nil
}

// stopRemoteSession stops the remote session if it is active.
func (i *Input) stopRemoteSession() error {
	if i.remoteSessionHandle != 0 {
		if err := evtClose(uintptr(i.remoteSessionHandle)); err != nil {
			return fmt.Errorf("failed to close remote session handle for server %s: %w", i.remote.Server, err)
		}
		i.remoteSessionHandle = 0
	}
	return nil
}

// isRemote checks if the input is configured for remote access.
func (i *Input) isRemote() bool {
	return i.remote.Server != ""
}

// isNonTransientError checks if the error is likely non-transient.
func isNonTransientError(err error) bool {
	return errors.Is(err, windows.ERROR_EVT_CHANNEL_NOT_FOUND) || errors.Is(err, windows.ERROR_ACCESS_DENIED)
}

// Start will start reading events from a subscription.
func (i *Input) Start(persister operator.Persister) error {
	ctx, cancel := context.WithCancel(context.Background())
	i.cancel = cancel

	i.persister = persister

	if i.isRemote() {
		if err := i.startRemoteSession(); err != nil {
			return fmt.Errorf("failed to start remote session for server %s: %w", i.remote.Server, err)
		}
	}

	i.bookmark = NewBookmark()
	offsetXML, err := i.getBookmarkOffset(ctx)
	if err != nil {
		_ = i.persister.Delete(ctx, i.getPersistKey())
	}

	if offsetXML != "" {
		if err := i.bookmark.Open(offsetXML); err != nil {
			if stopErr := i.stopRemoteSession(); stopErr != nil {
				i.Logger().Error("Failed to close remote session after failure to open bookmark", zap.Error(stopErr))
			}
			return fmt.Errorf("failed to open bookmark: %w", err)
		}
	}

	i.publisherCache = newPublisherCache()

	if i.isRemote() {
		// Opening a remote subscription (EvtSubscribe) initiates a synchronous Win32 RPC
		// network connection that can block for ~21s if the remote host is unreachable.
		// Defer remote subscription.Open() to the background reader goroutine so Start()
		// returns without blocking collector startup or reload.
		i.subscription = NewRemoteSubscription(i.remote.Server, i.Logger())
	} else {
		subscription := NewLocalSubscription(i.Logger())
		if err := subscription.Open(i.startAt, 0, i.channel, i.query, i.path, i.bookmark); err != nil {
			if isNonTransientError(err) {
				errorString := "failed to open local subscription"
				if closeErr := i.bookmark.Close(); closeErr != nil {
					i.Logger().Error("Failed to close bookmark after open failure", zap.Error(closeErr))
				}
				if !i.ignoreChannelErrors {
					return fmt.Errorf("%s, error: %w", errorString, err)
				}
				i.Logger().Warn(errorString, zap.Error(err))
				return nil
			}
			i.Logger().Warn("Transient error opening local subscription, continuing", zap.Error(err))
		}
		i.subscription = subscription
	}

	if i.eventDrivenScraping {
		cancelEvent, err := windows.CreateEvent(nil, 1, 0, nil) // manual-reset, initially non-signaled
		if err != nil {
			if closeErr := i.subscription.Close(); closeErr != nil {
				i.Logger().Error("Failed to close subscription after failure to create cancel event", zap.Error(closeErr))
			}
			if closeErr := i.bookmark.Close(); closeErr != nil {
				i.Logger().Error("Failed to close bookmark after failure to create cancel event", zap.Error(closeErr))
			}
			if stopErr := i.stopRemoteSession(); stopErr != nil {
				i.Logger().Error("Failed to close remote session after failure to create cancel event", zap.Error(stopErr))
			}
			return fmt.Errorf("failed to create cancel event: %w", err)
		}
		i.cancelEvent = cancelEvent
		i.wg.Add(1)
		go i.awaitAndReadEvents(ctx)
	} else {
		i.wg.Add(1)
		go i.pollAndRead(ctx)
	}

	return nil
}

// Stop will stop reading events from a subscription.
func (i *Input) Stop() error {
	// Warning: all calls made below must be safe to be done even if Start() was not called or failed.

	if i.cancel != nil {
		i.cancel()
	}

	if i.cancelEvent != 0 {
		// If this fails, wg.Wait() below will block forever since awaitAndReadEvents will never
		// return from WaitForMultipleObjects. Log loudly and continue.
		if err := windows.SetEvent(i.cancelEvent); err != nil {
			i.Logger().Error("Failed to signal cancel event during stop; shutdown may hang", zap.Error(err))
		}
	}

	i.wg.Wait()

	var errs error
	if i.cancelEvent != 0 {
		if err := windows.CloseHandle(i.cancelEvent); err != nil {
			errs = multierr.Append(errs, fmt.Errorf("failed to close cancel event: %w", err))
		}
		i.cancelEvent = 0
	}

	if err := i.subscription.Close(); err != nil {
		errs = multierr.Append(errs, fmt.Errorf("failed to close subscription: %w", err))
	}

	if err := i.bookmark.Close(); err != nil {
		errs = multierr.Append(errs, fmt.Errorf("failed to close bookmark: %w", err))
	}

	if err := i.publisherCache.evictAll(); err != nil {
		errs = multierr.Append(errs, fmt.Errorf("failed to close publishers: %w", err))
	}

	return multierr.Append(errs, i.stopRemoteSession())
}

// openRemoteSubscription opens the remote subscription on the background reader goroutine.
// It returns false if a non-transient channel error occurred and the reader loop should exit.
func (i *Input) openRemoteSubscription() bool {
	err := i.subscription.Open(i.startAt, uintptr(i.remoteSessionHandle), i.channel, i.query, i.path, i.bookmark)
	if err == nil {
		return true
	}

	if isNonTransientError(err) {
		errorString := fmt.Sprintf("failed to open subscription for remote server: %s", i.remote.Server)
		if i.ignoreChannelErrors {
			i.Logger().Warn(errorString, zap.Error(err))
		} else {
			i.Logger().Error(errorString, zap.Error(err))
			componentstatus.ReportStatus(i.host, componentstatus.NewFatalErrorEvent(fmt.Errorf("%s, error: %w", errorString, err)))
		}
		return false
	}

	i.Logger().Warn("Transient error opening subscription for remote server, continuing", zap.String("server", i.remote.Server), zap.Error(err))
	return true
}

func (i *Input) pollAndRead(ctx context.Context) {
	defer i.wg.Done()

	if i.isRemote() {
		if !i.openRemoteSubscription() || ctx.Err() != nil {
			return
		}
	}

	for {
		i.eventsReadInPollCycle = 0

		select {
		case <-ctx.Done():
			return
		case <-time.After(i.pollInterval):
			i.read(ctx)
		}
	}
}

func (i *Input) read(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		default:
			if !i.readBatch(ctx) {
				return
			}
		}
	}
}

// readWithRetry reads events from the subscription, handling RPC_S_INVALID_BOUND by closing and
// reopening the subscription with a halved batch size until a read succeeds or a non-retryable
// error occurs.
func (i *Input) readWithRetry(maxReads int) ([]Event, error) {
	events, err := i.subscription.Read(maxReads)
	if !errors.Is(err, windows.RPC_S_INVALID_BOUND) {
		return events, err
	}

	// Error is RPC_S_INVALID_BOUND. Close the subscription and reopen it with a halved batch size.
	if closeErr := i.subscription.Close(); closeErr != nil {
		return nil, fmt.Errorf("failed to close subscription during RPC_S_INVALID_BOUND recovery: %w", closeErr)
	}
	if openErr := i.subscription.Open(i.startAt, uintptr(i.remoteSessionHandle), i.channel, i.query, i.path, i.bookmark); openErr != nil {
		return nil, fmt.Errorf("failed to reopen subscription during RPC_S_INVALID_BOUND recovery: %w", openErr)
	}
	newMaxReads := max(maxReads/2, 1)
	i.currentMaxReads = newMaxReads
	i.Logger().Debug("Encountered RPC_S_INVALID_BOUND, reduced batch size", zap.Int("current_batch_size", i.currentMaxReads), zap.Int("original_batch_size", i.maxReads))
	return i.readWithRetry(newMaxReads)
}

// readBatch will read events from the subscription
func (i *Input) readBatch(ctx context.Context) bool {
	maxBatchSize := i.getCurrentBatchSize()
	if maxBatchSize <= 0 {
		return false
	}

	events, err := i.readWithRetry(maxBatchSize)
	if err != nil {
		i.Logger().Error("Failed to read events from subscription", zap.Error(err))
		if i.isRemote() && (errors.Is(err, windows.ERROR_INVALID_HANDLE) || errors.Is(err, errSubscriptionHandleNotOpen)) {
			i.Logger().Info("Resubscribing, closing remote subscription")
			closeErr := i.subscription.Close()
			if closeErr != nil {
				i.Logger().Error("Failed to close remote subscription", zap.Error(closeErr))
				return false
			}
			if err := i.stopRemoteSession(); err != nil {
				i.Logger().Error("Failed to close remote session", zap.Error(err))
			}
			i.Logger().Info("Resubscribing, creating remote subscription")
			i.subscription = NewRemoteSubscription(i.remote.Server, i.Logger())
			if err := i.startRemoteSession(); err != nil {
				i.Logger().Error("Failed to re-establish remote session", zap.String("server", i.remote.Server), zap.Error(err))
				return false
			}
			if err := i.subscription.Open(i.startAt, uintptr(i.remoteSessionHandle), i.channel, i.query, i.path, i.bookmark); err != nil {
				i.Logger().Error("Failed to re-open subscription for remote server", zap.String("server", i.remote.Server), zap.Error(err))
				return false
			}
		}
		return false
	}

	for n, event := range events {
		if err := i.processEvent(ctx, event); err != nil {
			i.Logger().Error("process event", zap.Error(err))
		}
		if len(events) == n+1 {
			i.updateBookmarkOffset(ctx, event)
		}
		event.Close()
	}

	i.eventsReadInPollCycle += len(events)
	return len(events) != 0
}

// awaitAndReadEvents is the event-driven alternative to pollAndRead. Instead of sleeping
// for a fixed interval it blocks on a Windows wait object that is signaled by the subscription
// when new events arrive. This reduces latency and avoids unnecessary wakeups.
func (i *Input) awaitAndReadEvents(ctx context.Context) {
	defer i.wg.Done()

	if i.isRemote() {
		if !i.openRemoteSubscription() || ctx.Err() != nil {
			return
		}
	}

	timeoutMs := uint32(i.waitTimeout.Milliseconds())
	for {
		if i.subscription.signalEvent == 0 {
			select {
			case <-ctx.Done():
				return
			case <-time.After(i.waitTimeout):
			}
		} else {
			ready, err := i.subscription.Wait(i.cancelEvent, timeoutMs)
			if err != nil {
				i.Logger().Error("Failed to wait for subscription signal", zap.Error(err))
				return
			}
			if !ready {
				// cancel event was signaled
				return
			}
		}

		i.eventsReadInPollCycle = 0
		i.read(ctx)
	}
}

func (i *Input) getPublisherName(event Event) (name string, excluded bool) {
	providerName, err := event.GetPublisherName(i.buffer)
	if err != nil {
		i.Logger().Error("Failed to get provider name", zap.Error(err))
		return "", true
	}
	if _, exclude := i.excludeProviders[providerName]; exclude {
		return "", true
	}

	return providerName, false
}

func (i *Input) renderSimpleAndSend(ctx context.Context, event Event) error {
	render := event.RenderSimple
	if i.raw {
		render = event.RenderSimpleRaw
	}
	simpleEvent, err := render(i.buffer)
	if err != nil {
		return fmt.Errorf("render simple event: %w", err)
	}
	return i.sendEvent(ctx, simpleEvent)
}

func (i *Input) renderDeepAndSend(ctx context.Context, event Event, publisher Publisher) error {
	render := event.RenderDeep
	if i.raw {
		render = event.RenderDeepRaw
	}
	deepEvent, err := render(i.buffer, publisher)
	if err == nil {
		return i.sendEvent(ctx, deepEvent)
	}
	return multierr.Append(
		fmt.Errorf("render deep event: %w", err),
		i.renderSimpleAndSend(ctx, event),
	)
}

// processEvent will process and send an event retrieved from windows event log.
func (i *Input) processEventWithoutRenderingInfo(ctx context.Context, event Event) error {
	if len(i.excludeProviders) == 0 {
		return i.renderSimpleAndSend(ctx, event)
	}
	if _, exclude := i.getPublisherName(event); exclude {
		return nil
	}
	return i.renderSimpleAndSend(ctx, event)
}

func (i *Input) processEventWithRenderingInfo(ctx context.Context, event Event) error {
	providerName, exclude := i.getPublisherName(event)
	if exclude {
		return nil
	}

	publisher, err := i.publisherCache.get(providerName, i.path)
	if err != nil {
		return multierr.Append(
			fmt.Errorf("open event source for provider %q: %w", providerName, err),
			i.renderSimpleAndSend(ctx, event),
		)
	}

	if publisher.Valid() {
		return i.renderDeepAndSend(ctx, event, publisher)
	}
	return i.renderSimpleAndSend(ctx, event)
}

// sendEvent will send a parsedEvent as an entry to the operator's output.
//
// raw=true path: only event.getOriginal(), event.getSystemTime(), event.getLevel(),
// and event.getRenderedLevel() are called. If you add a field access here that
// runs when raw=true, add a corresponding method to parsedEvent and rawParsedEvent.
func (i *Input) sendEvent(ctx context.Context, event parsedEvent) error {
	var body any = event.getOriginal()
	if !i.raw {
		body = formattedBody(event.toEventXML(), i.eventDataFormat)
	}

	e, err := i.NewEntry(body)
	if err != nil {
		return fmt.Errorf("create entry: %w", err)
	}

	e.Timestamp = parseTimestamp(event.getSystemTime())
	e.Severity = parseSeverity(event.getRenderedLevel(), event.getLevel())

	if i.remote.Server != "" {
		e.AddAttribute("server.address", i.remote.Server)
	}

	if i.includeLogRecordOriginal {
		e.AddAttribute(string(conventions.LogRecordOriginalKey), event.getOriginal())
	}

	return i.Write(ctx, e)
}

// getBookmarkXML will get the bookmark xml from the offsets database.
func (i *Input) getBookmarkOffset(ctx context.Context) (string, error) {
	bytes, err := i.persister.Get(ctx, i.getPersistKey())
	return string(bytes), err
}

// updateBookmark will update the bookmark xml and save it in the offsets database.
func (i *Input) updateBookmarkOffset(ctx context.Context, event Event) {
	if err := i.bookmark.Update(event); err != nil {
		i.Logger().Error("Failed to update bookmark from event", zap.Error(err))
		return
	}

	bookmarkXML, err := i.bookmark.Render(i.buffer)
	if err != nil {
		i.Logger().Error("Failed to render bookmark xml", zap.Error(err))
		return
	}

	if err := i.persister.Set(ctx, i.getPersistKey(), []byte(bookmarkXML)); err != nil {
		i.Logger().Error("failed to set offsets", zap.Error(err))
		return
	}
}

func (i *Input) getPersistKey() string {
	if i.query != nil {
		return *i.query
	}

	return i.channel
}

func (i *Input) getCurrentBatchSize() int {
	if i.maxEventsPerPollCycle == 0 {
		return i.currentMaxReads
	}

	return min(i.currentMaxReads, i.maxEventsPerPollCycle-i.eventsReadInPollCycle)
}
