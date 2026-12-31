// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build windows

package windows // import "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/operator/input/windows"

import (
	"errors"
	"fmt"
	"slices"
	"syscall"
	"unsafe"

	"go.uber.org/multierr"
	"go.uber.org/zap"
	"golang.org/x/sys/windows"
)

// Subscription is a subscription to a windows eventlog channel.
type Subscription struct {
	handle      uintptr
	signalEvent windows.Handle
	Server      string
	logger      *zap.Logger
}

// Open will open the subscription handle.
// It returns an error if the subscription handle is already open or if any step in the process fails.
// If the remote server is not reachable, it returns an error indicating the failure.
// If tolerateQueryErrors is set and the query can not be subscribed to because of some of its channels,
// those channels are skipped with a warning instead of failing the whole subscription, unless every channel fails.
func (s *Subscription) Open(startAt string, sessionHandle uintptr, channel string, query, path *string, bookmark Bookmark, tolerateQueryErrors bool) error {
	if s.handle != 0 {
		return errors.New("subscription handle is already open")
	}

	signalEvent, err := windows.CreateEvent(nil, 0, 0, nil)
	if err != nil {
		return fmt.Errorf("failed to create signal handle: %w", err)
	}
	// Close the signal handle on any failure path below.
	closeSignalOnErr := true
	defer func() {
		if closeSignalOnErr {
			if closeErr := windows.CloseHandle(signalEvent); closeErr != nil && s.logger != nil {
				s.logger.Error("Failed to close signal event handle during subscription open failure", zap.Error(closeErr))
			}
		}
	}()

	if channel != "" && query != nil {
		return errors.New("can not supply both query and channel")
	}

	channelPtr, err := syscall.UTF16PtrFromString(channel)
	if err != nil {
		return fmt.Errorf("failed to convert channel to utf16: %w", err)
	}

	var queryPtr *uint16
	if query != nil {
		if queryPtr, err = syscall.UTF16PtrFromString(*query); err != nil {
			return fmt.Errorf("failed to convert XML query to utf16: %w", err)
		}
	}

	var subscriptionHandle uintptr
	if path != nil {
		var pathPtr *uint16
		pathPtr, err = syscall.UTF16PtrFromString(*path)
		if err != nil {
			return fmt.Errorf("failed to convert path to utf16: %w", err)
		}

		var pathExpandedSize uint32
		pathExpandedSize, err = windows.ExpandEnvironmentStrings(pathPtr, nil, 0)
		if err != nil {
			return fmt.Errorf("failed to get expanded path size: %w", err)
		}
		pathExpanded := make([]uint16, pathExpandedSize+2) // Terminating null character and + 1 character
		_, err = windows.ExpandEnvironmentStrings(pathPtr, &pathExpanded[0], uint32(len(pathExpanded)))
		if err != nil {
			return fmt.Errorf("failed to expand path: %w", err)
		}

		subscriptionHandle, err = evtQuery(sessionHandle, &pathExpanded[0], queryPtr, EvtQueryFilePath)
		if err != nil {
			return fmt.Errorf("failed to query events from %s: %w", *path, err)
		}
	} else {
		flags := s.createFlags(startAt, bookmark)
		subscriptionHandle, err = evtSubscribe(sessionHandle, signalEvent, channelPtr, queryPtr, bookmark.handle, 0, 0, flags)
		if tolerateQueryErrors && query != nil && isNonTransientError(err) {
			subscriptionHandle, err = s.subscribeSkippingChannels(sessionHandle, signalEvent, channelPtr, queryPtr, bookmark.handle, flags, err)
		}
		if err != nil {
			return fmt.Errorf("failed to subscribe to %s channel: %w", channel, err)
		}
	}

	closeSignalOnErr = false // success — handle is now owned by the Subscription

	s.handle = subscriptionHandle
	s.signalEvent = signalEvent
	return nil
}

// subscribeSkippingChannels subscribes to the query with EvtSubscribeTolerateQueryErrors and logs a warning for each
// channel of the query that is skipped. The flag also lets a query succeed when every one of its channels fails, so
// in that case it returns strictErr, the error of the subscription without the flag.
func (s *Subscription) subscribeSkippingChannels(sessionHandle uintptr, signalEvent windows.Handle, channelPtr, queryPtr *uint16, bookmarkHandle uintptr, flags uint32, strictErr error) (uintptr, error) {
	handle, err := evtSubscribe(sessionHandle, signalEvent, channelPtr, queryPtr, bookmarkHandle, 0, 0, flags|EvtSubscribeTolerateQueryErrors)
	if err != nil {
		return 0, err
	}

	names, statuses, err := queryChannelStatuses(handle)
	if err != nil {
		return 0, multierr.Append(fmt.Errorf("failed to get the status of the channels of the query: %w", err), evtClose(handle))
	}
	var skipped []int
	for i, status := range statuses {
		if status != 0 {
			skipped = append(skipped, i)
		}
	}
	if len(skipped) == len(names) {
		return 0, multierr.Append(strictErr, evtClose(handle))
	}
	if s.logger != nil {
		for _, i := range skipped {
			s.logger.Warn("Skipping a channel of the query that can not be subscribed to", zap.String("channel", names[i]), zap.Error(syscall.Errno(statuses[i])))
		}
	}
	return handle, nil
}

// queryChannelStatuses returns the channels of a query or subscription, and the Win32 error code of each (0 on success).
var queryChannelStatuses = func(handle uintptr) ([]string, []uint32, error) {
	names, err := getQueryInfo(handle, evtQueryNames, evtVarTypeString)
	if err != nil {
		return nil, nil, err
	}
	statuses, err := getQueryInfo(handle, evtQueryStatuses, evtVarTypeUInt32)
	if err != nil {
		return nil, nil, err
	}
	if names.count != statuses.count {
		return nil, nil, fmt.Errorf("got %d statuses for %d channels", statuses.count, names.count)
	}

	channels := make([]string, names.count)
	for i, name := range unsafe.Slice((**uint16)(names.array), names.count) {
		channels[i] = windows.UTF16PtrToString(name)
	}
	return channels, slices.Clone(unsafe.Slice((*uint32)(statuses.array), statuses.count)), nil
}

// getQueryInfo returns an array property of a query or subscription. The array lives in the returned variant's buffer.
func getQueryInfo(handle uintptr, propertyID, elementType uint32) (*evtVariant, error) {
	size, err := evtGetQueryInfo(handle, propertyID, 0, nil)
	if !errors.Is(err, ErrorInsufficientBuffer) {
		return nil, fmt.Errorf("failed to get the size of query property %d: %w", propertyID, err)
	}

	size = max(size, uint32(unsafe.Sizeof(evtVariant{})))
	buffer := make([]uint64, (size+7)/8) // uint64 keeps the EVT_VARIANT 8-byte aligned
	if _, err = evtGetQueryInfo(handle, propertyID, size, (*byte)(unsafe.Pointer(&buffer[0]))); err != nil {
		return nil, fmt.Errorf("failed to get query property %d: %w", propertyID, err)
	}
	variant := (*evtVariant)(unsafe.Pointer(&buffer[0]))
	if variant.typ != elementType|evtVariantTypeArray {
		return nil, fmt.Errorf("query property %d has type %d, expected an array of %d", propertyID, variant.typ, elementType)
	}
	return variant, nil
}

// Close will close the subscription.
func (s *Subscription) Close() error {
	if s.handle == 0 {
		return nil
	}

	var errs error
	if err := evtClose(s.handle); err != nil {
		errs = multierr.Append(errs, fmt.Errorf("failed to close subscription handle: %w", err))
	} else {
		s.handle = 0
	}

	if s.signalEvent != 0 {
		if err := windows.CloseHandle(s.signalEvent); err != nil {
			errs = multierr.Append(errs, fmt.Errorf("failed to close signal event handle: %w", err))
		} else {
			s.signalEvent = 0
		}
	}

	return errs
}

var errSubscriptionHandleNotOpen = errors.New("subscription handle is not open")

// Wait blocks until the subscription has new events, the cancel event is signaled, or the timeout
// elapses. Returns true if events may be available (subscription signal fired or timeout elapsed),
// false if the cancel event was signaled (caller should stop).
func (s *Subscription) Wait(cancelEvent windows.Handle, timeoutMs uint32) (bool, error) {
	if s.signalEvent == 0 {
		return false, errors.New("subscription signal handle is not open")
	}

	handles := []windows.Handle{s.signalEvent, cancelEvent}
	event, err := windows.WaitForMultipleObjects(handles, false, timeoutMs)
	if err != nil {
		return false, fmt.Errorf("failed to wait for subscription signal: %w", err)
	}

	// WAIT_OBJECT_0+1 means the cancel event (index 1) fired — caller should stop.
	if event == windows.WAIT_OBJECT_0+1 {
		return false, nil
	}

	// WAIT_OBJECT_0 (subscription signal) or WAIT_TIMEOUT (safety-net poll) — events may be available.
	return true, nil
}

// Read reads up to maxReads events from the subscription.
func (s *Subscription) Read(maxReads int) ([]Event, error) {
	if s.handle == 0 {
		return nil, errSubscriptionHandleNotOpen
	}

	if maxReads < 1 {
		return nil, errors.New("max reads must be greater than 0")
	}

	eventHandles := make([]uintptr, maxReads)
	var eventsRead uint32

	err := evtNext(s.handle, uint32(maxReads), &eventHandles[0], 0, 0, &eventsRead)

	if errors.Is(err, ErrorInvalidOperation) && eventsRead == 0 {
		return nil, nil
	}

	if err != nil && !errors.Is(err, windows.ERROR_NO_MORE_ITEMS) {
		return nil, err
	}

	events := make([]Event, 0, eventsRead)
	for _, eventHandle := range eventHandles[:eventsRead] {
		events = append(events, NewEvent(eventHandle))
	}

	return events, nil
}

// createFlags will create the necessary subscription flags from the supplied arguments.
func (*Subscription) createFlags(startAt string, bookmark Bookmark) uint32 {
	if bookmark.handle != 0 {
		return EvtSubscribeStartAfterBookmark
	}

	if startAt == "beginning" {
		return EvtSubscribeStartAtOldestRecord
	}

	return EvtSubscribeToFutureEvents
}

// NewRemoteSubscription will create a new remote subscription with an empty handle.
func NewRemoteSubscription(server string, logger *zap.Logger) Subscription {
	return Subscription{
		Server: server,
		handle: 0,
		logger: logger,
	}
}

// NewLocalSubscription will create a new local subscription with an empty handle.
func NewLocalSubscription(logger *zap.Logger) Subscription {
	return Subscription{
		Server: "",
		handle: 0,
		logger: logger,
	}
}
