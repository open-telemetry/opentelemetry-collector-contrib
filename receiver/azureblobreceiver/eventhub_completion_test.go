// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package azureblobreceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/azureblobreceiver"

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/messaging/azeventhubs/v2"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/bloberror"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/container"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

func TestReplayAfterCheckpointFailure(t *testing.T) {
	receipts := newTestCompletionStore()
	remaining := map[string]bool{"a": true, "b": true}
	var consumed []string
	blobs := &processorTestBlobs{
		read: func(_ context.Context, _, name string) (*blobDownload, error) {
			if !remaining[name] {
				return nil, &azcore.ResponseError{ErrorCode: string(bloberror.BlobNotFound)}
			}
			return testBlobDownload(name), nil
		},
		deleteVersion: func(_ context.Context, _, name string, etag azcore.ETag) error {
			assert.Equal(t, azcore.ETag(name), etag)
			if !remaining[name] {
				return &azcore.ResponseError{ErrorCode: string(bloberror.BlobNotFound)}
			}
			delete(remaining, name)
			return nil
		},
	}
	consumer := &mockLogsDataConsumer{}
	consumer.On("consumeLogs", mock.Anything, mock.Anything).Return(func(_ context.Context, reader io.Reader) error {
		data, err := io.ReadAll(reader)
		require.NoError(t, err)
		consumed = append(consumed, string(data))
		return nil
	})
	checkpoint := int64(0)
	for attempt := range 2 {
		// A new receiver represents a restart or ownership handoff.
		handler := getEventHubEventHandler(t, blobs)
		handler.completionStore = receipts
		handler.setLogsDataConsumer(consumer)
		ctx, cancel := context.WithCancel(t.Context())
		partition := &processorTestPartition{
			receive: func(context.Context) ([]*azeventhubs.ReceivedEventData, error) {
				return []*azeventhubs.ReceivedEventData{blobNotification(1, "a"), blobNotification(2, "b")}, nil
			},
			checkpoint: func(_ context.Context, event *azeventhubs.ReceivedEventData) error {
				if attempt == 0 {
					return errors.New("checkpoint storage unavailable")
				}
				checkpoint = event.SequenceNumber
				if checkpoint == 2 {
					cancel()
				}
				return nil
			},
		}
		handler.processPartition(ctx, partition)
		cancel()
		assert.Equal(t, 1, partition.closes)
		if attempt == 0 {
			assert.Zero(t, checkpoint)
			assert.Equal(t, []string{"a"}, consumed)
			assert.Equal(t, map[string]bool{"b": true}, remaining)
		}
	}
	assert.Equal(t, int64(2), checkpoint)
	assert.Equal(t, []string{"a", "b"}, consumed)
	assert.Empty(t, remaining)
}

func TestDuplicateNotificationPreservesReplacement(t *testing.T) {
	version := azcore.ETag("original")
	reads := 0
	blobs := &processorTestBlobs{
		read: func(context.Context, string, string) (*blobDownload, error) {
			reads++
			return testBlobDownload(string(version)), nil
		},
		deleteVersion: func(_ context.Context, _, _ string, etag azcore.ETag) error {
			if etag != version {
				return &azcore.ResponseError{ErrorCode: string(bloberror.ConditionNotMet)}
			}
			version = ""
			return nil
		},
	}
	handler := getEventHubEventHandler(t, blobs)
	handler.completionStore = newTestCompletionStore()
	consumer := newMockLogsDataConsumer()
	handler.setLogsDataConsumer(consumer)
	require.NoError(t, handler.newMessageHandler(t.Context(), blobNotification(1, "a")))
	assert.Empty(t, version)
	version = "replacement"
	// The same Event Grid event can arrive at a new Event Hub position.
	require.NoError(t, handler.newMessageHandler(t.Context(), blobNotification(20, "a")))
	assert.Equal(t, azcore.ETag("replacement"), version)
	assert.Equal(t, 1, reads)

	event := blobNotification(21, "a")
	event.Body = []byte(strings.ReplaceAll(string(event.Body), "event-a", "replacement-event"))
	require.NoError(t, handler.newMessageHandler(t.Context(), event))
	assert.Empty(t, version)
	assert.Equal(t, 2, reads)
	consumer.AssertNumberOfCalls(t, "consumeLogs", 2)
}

func TestCompletionFailurePreservesSource(t *testing.T) {
	for _, failAt := range []string{"load", "save", "etag", "cancel", "event-id"} {
		t.Run(failAt, func(t *testing.T) {
			failure := errors.New("storage unavailable")
			receipts := newTestCompletionStore()
			if failAt == "load" {
				receipts.loadFunc = func(context.Context, string) (azcore.ETag, error) { return "", failure }
			}
			if failAt == "save" {
				receipts.saveFunc = func(context.Context, string, azcore.ETag) error { return failure }
			}
			body := &trackedReadCloser{Reader: strings.NewReader("a")}
			reads := 0
			blobs := &processorTestBlobs{read: func(context.Context, string, string) (*blobDownload, error) {
				reads++
				download := testBlobDownload("a")
				download.ReadCloser = body
				if failAt == "etag" {
					download.etag = nil
				}
				return download, nil
			}}
			handler := getEventHubEventHandler(t, blobs)
			handler.completionStore = receipts
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			consumer := &mockLogsDataConsumer{}
			consumer.On("consumeLogs", mock.Anything, mock.Anything).Run(func(mock.Arguments) {
				if failAt == "cancel" {
					cancel()
				}
			}).Return(nil)
			handler.setLogsDataConsumer(consumer)
			event := blobNotification(1, "a")
			if failAt == "event-id" {
				event.Body = []byte(strings.ReplaceAll(string(event.Body), `"id":"event-a",`, ""))
			}
			err := handler.newMessageHandler(ctx, event)
			require.Error(t, err)
			if failAt == "load" || failAt == "save" {
				require.ErrorIs(t, err, failure)
			}
			assert.Empty(t, receipts.receipts)
			assert.Equal(t, reads, body.closes)
			calls := 0
			if failAt == "save" || failAt == "cancel" {
				calls = 1
			}
			consumer.AssertNumberOfCalls(t, "consumeLogs", calls)
		})
	}
}

func TestCompletionStoreRoundTrip(t *testing.T) {
	var saved string
	var responseBody *trackedReadCloser
	client, err := container.NewClientWithNoCredential(storageAccountURL+"/checkpoints", &container.ClientOptions{
		ClientOptions: azcore.ClientOptions{Transport: blobTransport(func(req *http.Request) (*http.Response, error) {
			assert.Equal(t, "/checkpoints/completed/hub/group/event", req.URL.Path)
			status := http.StatusOK
			if req.Method == http.MethodPut {
				data, readErr := io.ReadAll(req.Body)
				require.NoError(t, readErr)
				saved = string(data)
				status = http.StatusCreated
			}
			responseBody = &trackedReadCloser{Reader: strings.NewReader(saved)}
			return &http.Response{StatusCode: status, Header: http.Header{}, Body: responseBody, Request: req}, nil
		})},
	})
	require.NoError(t, err)
	store := &azureBlobCompletionStore{container: client, prefix: "completed/hub/group/"}
	require.NoError(t, store.save(t.Context(), "event", `"version"`))
	assert.JSONEq(t, `{"etag":"\"version\""}`, saved)
	etag, err := store.load(t.Context(), "event")
	require.NoError(t, err)
	assert.Equal(t, azcore.ETag(`"version"`), etag)
	assert.Equal(t, 1, responseBody.closes)
}

func TestCompletionStoreReadFailures(t *testing.T) {
	for _, tt := range []struct {
		name      string
		status    int
		code      string
		body      string
		wantError bool
	}{
		{name: "new event", status: http.StatusNotFound, code: string(bloberror.BlobNotFound)},
		{name: "missing container", status: http.StatusNotFound, code: string(bloberror.ContainerNotFound), wantError: true},
		{name: "denied", status: http.StatusForbidden, code: string(bloberror.AuthorizationFailure), wantError: true},
		{name: "corrupt receipt", status: http.StatusOK, body: "invalid JSON", wantError: true},
		{name: "missing version", status: http.StatusOK, body: `{}`, wantError: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			client, err := container.NewClientWithNoCredential(storageAccountURL+"/checkpoints", &container.ClientOptions{
				ClientOptions: azcore.ClientOptions{Retry: policy.RetryOptions{MaxRetries: -1}, Transport: blobTransport(func(req *http.Request) (*http.Response, error) {
					return &http.Response{StatusCode: tt.status, Header: http.Header{"X-Ms-Error-Code": {tt.code}}, Body: io.NopCloser(strings.NewReader(tt.body)), Request: req}, nil
				})},
			})
			require.NoError(t, err)
			store := &azureBlobCompletionStore{container: client}
			etag, err := store.load(t.Context(), "event")
			if tt.wantError {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			assert.Empty(t, etag)
		})
	}
}

func testBlobDownload(contents string) *blobDownload {
	etag := azcore.ETag(contents)
	return &blobDownload{ReadCloser: io.NopCloser(strings.NewReader(contents)), etag: &etag}
}

type testCompletionStore struct {
	mu       sync.Mutex
	receipts map[string]azcore.ETag
	loadFunc func(context.Context, string) (azcore.ETag, error)
	saveFunc func(context.Context, string, azcore.ETag) error
}

func newTestCompletionStore() *testCompletionStore {
	return &testCompletionStore{receipts: make(map[string]azcore.ETag)}
}

func (s *testCompletionStore) load(ctx context.Context, key string) (azcore.ETag, error) {
	if s.loadFunc != nil {
		return s.loadFunc(ctx, key)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.receipts[key], nil
}

func (s *testCompletionStore) save(ctx context.Context, key string, etag azcore.ETag) error {
	if s.saveFunc != nil {
		return s.saveFunc(ctx, key, etag)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.receipts[key] = etag
	return nil
}
