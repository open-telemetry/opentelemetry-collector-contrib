// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package azureblobreceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/azureblobreceiver"

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/messaging/azeventhubs/v2"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/bloberror"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

func TestPartitionCheckpointsOnlySuccessfulEvents(t *testing.T) {
	failure := errors.New("operation failed")
	for _, failAt := range []string{"", "load-b", "read-b", "consume-b", "save-b", "delete-b", "checkpoint-2"} {
		t.Run(failAt, func(t *testing.T) {
			nextLoad := 0
			var operations []string
			op := func(name string) error {
				operations = append(operations, name)
				if name == failAt {
					return failure
				}
				return nil
			}
			blobs := &processorTestBlobs{
				read: func(_ context.Context, _, name string) (*blobDownload, error) {
					return testBlobDownload(name), op("read-" + name)
				},
				delete: func(_ context.Context, _, name string) error { return op("delete-" + name) },
			}
			handler := getEventHubEventHandler(t, blobs)
			handler.completionStore = &testCompletionStore{
				loadFunc: func(context.Context, string) (azcore.ETag, error) {
					name := []string{"a", "b", "c"}[nextLoad]
					nextLoad++
					return "", op("load-" + name)
				},
				saveFunc: func(_ context.Context, _ string, etag azcore.ETag) error { return op("save-" + string(etag)) },
			}
			consumer := &mockLogsDataConsumer{}
			consumer.On("consumeLogs", mock.Anything, mock.Anything).Return(func(_ context.Context, reader io.Reader) error {
				data, err := io.ReadAll(reader)
				require.NoError(t, err)
				return op("consume-" + string(data))
			})
			handler.setLogsDataConsumer(consumer)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			calls := 0
			checkpoint := int64(0)
			partition := &processorTestPartition{
				receive: func(context.Context) ([]*azeventhubs.ReceivedEventData, error) {
					calls++
					if calls > 1 {
						cancel()
						return nil, context.Canceled
					}
					return []*azeventhubs.ReceivedEventData{blobNotification(1, "a"), blobNotification(2, "b"), blobNotification(3, "c")}, context.DeadlineExceeded
				},
				checkpoint: func(_ context.Context, event *azeventhubs.ReceivedEventData) error {
					if err := op(fmt.Sprintf("checkpoint-%d", event.SequenceNumber)); err != nil {
						return err
					}
					checkpoint = event.SequenceNumber
					return nil
				},
			}
			handler.processPartition(ctx, partition)
			want := []string{"load-a", "read-a", "consume-a", "save-a", "delete-a", "checkpoint-1", "load-b", "read-b", "consume-b", "save-b", "delete-b", "checkpoint-2", "load-c", "read-c", "consume-c", "save-c", "delete-c", "checkpoint-3"}
			if failAt != "" {
				for i, step := range want {
					if step == failAt {
						want = want[:i+1]
						break
					}
				}
				assert.Equal(t, int64(1), checkpoint)
			} else {
				assert.Equal(t, int64(3), checkpoint)
			}
			assert.Equal(t, want, operations)
			assert.Equal(t, 1, partition.closes)
		})
	}
}

func TestPartitionStopsOnReceiveFailure(t *testing.T) {
	for _, err := range []error{
		errors.New("connection failed"),
		&azeventhubs.Error{Code: azeventhubs.ErrorCodeOwnershipLost},
	} {
		t.Run(err.Error(), func(t *testing.T) {
			handler := getEventHubEventHandler(t, &mockBlobClient{})
			partition := &processorTestPartition{receive: func(context.Context) ([]*azeventhubs.ReceivedEventData, error) {
				return []*azeventhubs.ReceivedEventData{blobNotification(1, "a")}, err
			}}
			handler.processPartition(t.Context(), partition)
			assert.Equal(t, 1, partition.closes)
		})
	}
}

func TestPartitionDoesNotCheckpointAfterCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	blobs := newMockBlobClient()
	handler := getEventHubEventHandler(t, blobs)
	consumer := &mockLogsDataConsumer{}
	consumer.On("consumeLogs", mock.Anything, mock.Anything).Run(func(mock.Arguments) { cancel() }).Return(nil)
	handler.setLogsDataConsumer(consumer)
	partition := &processorTestPartition{receive: func(context.Context) ([]*azeventhubs.ReceivedEventData, error) {
		return []*azeventhubs.ReceivedEventData{getEventHubEvent(logEventData)}, nil
	}}
	handler.processPartition(ctx, partition)
	assert.Equal(t, 1, partition.closes)
}

func TestPartitionDoesNotCheckpointInvalidNotification(t *testing.T) {
	for _, body := range []string{"invalid JSON", "[]", `[{"eventType":"Microsoft.Storage.BlobCreated","subject":"invalid subject"}]`} {
		t.Run(body, func(t *testing.T) {
			handler := getEventHubEventHandler(t, &mockBlobClient{})
			partition := &processorTestPartition{receive: func(context.Context) ([]*azeventhubs.ReceivedEventData, error) {
				return []*azeventhubs.ReceivedEventData{getEventHubEvent([]byte(body)), blobNotification(2, "later")}, nil
			}}
			handler.processPartition(t.Context(), partition)
			assert.Equal(t, 1, partition.closes)
		})
	}
}

func TestPartitionCheckpointsWholeNotification(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var consumed []string
	blobs := &processorTestBlobs{
		read: func(_ context.Context, _, name string) (*blobDownload, error) {
			return testBlobDownload(name), nil
		},
		delete: func(context.Context, string, string) error { return nil },
	}
	handler := getEventHubEventHandler(t, blobs)
	handler.completionStore = newTestCompletionStore()
	consumer := &mockLogsDataConsumer{}
	consumer.On("consumeLogs", mock.Anything, mock.Anything).Return(func(_ context.Context, reader io.Reader) error {
		data, err := io.ReadAll(reader)
		require.NoError(t, err)
		consumed = append(consumed, string(data))
		return nil
	})
	handler.setLogsDataConsumer(consumer)
	event := getEventHubEvent([]byte(`[
		{"eventType":"Microsoft.Storage.BlobDeleted"},
		{"id":"event-a","eventType":"Microsoft.Storage.BlobCreated","subject":"/blobServices/default/containers/logs/blobs/a"},
		{"id":"event-b","eventType":"Microsoft.Storage.BlobCreated","subject":"/blobServices/default/containers/logs/blobs/b"}
	]`))
	checkpoints := 0
	partition := &processorTestPartition{
		receive: func(context.Context) ([]*azeventhubs.ReceivedEventData, error) {
			return []*azeventhubs.ReceivedEventData{event}, nil
		},
		checkpoint: func(_ context.Context, got *azeventhubs.ReceivedEventData) error {
			assert.Same(t, event, got)
			assert.Equal(t, []string{"a", "b"}, consumed)
			checkpoints++
			cancel()
			return nil
		},
	}
	handler.processPartition(ctx, partition)
	assert.Equal(t, 1, checkpoints)
	assert.Equal(t, 1, partition.closes)
}

func TestEventArrayReplayAfterPartialFailure(t *testing.T) {
	missing := &azcore.ResponseError{StatusCode: http.StatusNotFound, ErrorCode: string(bloberror.BlobNotFound)}
	remaining := map[string]bool{"a": true, "b": true, "c": true}
	var consumed []string
	blobs := &processorTestBlobs{
		read: func(_ context.Context, _, name string) (*blobDownload, error) {
			if !remaining[name] {
				return nil, missing
			}
			return testBlobDownload(name), nil
		},
		delete: func(_ context.Context, _, name string) error {
			delete(remaining, name)
			return nil
		},
	}
	handler := getEventHubEventHandler(t, blobs)
	handler.completionStore = newTestCompletionStore()
	failure := errors.New("downstream unavailable")
	consumer := &mockLogsDataConsumer{}
	consumer.On("consumeLogs", mock.Anything, mock.Anything).Return(func(_ context.Context, reader io.Reader) error {
		data, err := io.ReadAll(reader)
		require.NoError(t, err)
		if string(data) == "b" && failure != nil {
			return failure
		}
		consumed = append(consumed, string(data))
		return nil
	})
	handler.setLogsDataConsumer(consumer)
	event := blobNotification(1, "a", "b", "c")
	require.ErrorIs(t, handler.newMessageHandler(t.Context(), event), failure)
	assert.Equal(t, []string{"a"}, consumed)
	assert.Equal(t, map[string]bool{"b": true, "c": true}, remaining)

	failure = nil
	restarted := getEventHubEventHandler(t, blobs)
	restarted.completionStore = handler.completionStore
	restarted.setLogsDataConsumer(consumer)
	handler = restarted
	require.NoError(t, handler.newMessageHandler(t.Context(), event))
	assert.Equal(t, []string{"a", "b", "c"}, consumed)
	assert.Empty(t, remaining)
}

func TestMissingBlobPolicy(t *testing.T) {
	for _, code := range []bloberror.Code{bloberror.BlobNotFound, bloberror.ContainerNotFound, bloberror.AuthenticationFailed} {
		for _, ignore := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/ignore=%v", code, ignore), func(t *testing.T) {
				failure := &azcore.ResponseError{StatusCode: http.StatusNotFound, ErrorCode: string(code)}
				blobs := &processorTestBlobs{read: func(context.Context, string, string) (*blobDownload, error) { return nil, failure }}
				handler := getEventHubEventHandler(t, blobs)
				handler.ignoreMissingBlobs = ignore
				handler.completionStore = newTestCompletionStore()
				handler.setLogsDataConsumer(newMockLogsDataConsumer())
				err := handler.newMessageHandler(t.Context(), blobNotification(1, "a"))
				if ignore && code == bloberror.BlobNotFound {
					require.NoError(t, err)
				} else {
					require.ErrorIs(t, err, failure)
				}
			})
		}
	}
}

func TestDeleteFailurePolicy(t *testing.T) {
	for _, coordinated := range []bool{false, true} {
		for _, ignore := range []bool{false, true} {
			for _, code := range []bloberror.Code{bloberror.BlobNotFound, bloberror.ConditionNotMet, bloberror.ContainerNotFound, bloberror.AuthorizationFailure} {
				t.Run(fmt.Sprintf("coordinated=%v/ignore=%v/%s", coordinated, ignore, code), func(t *testing.T) {
					failure := &azcore.ResponseError{ErrorCode: string(code)}
					blobs := &processorTestBlobs{
						read: func(context.Context, string, string) (*blobDownload, error) {
							return testBlobDownload("a"), nil
						},
						delete: func(context.Context, string, string) error { return failure },
					}
					handler := getEventHubEventHandler(t, blobs)
					if coordinated {
						handler.completionStore = newTestCompletionStore()
					}
					handler.ignoreMissingBlobs = ignore
					handler.setLogsDataConsumer(newMockLogsDataConsumer())
					err := handler.newMessageHandler(t.Context(), blobNotification(1, "a"))
					if !coordinated || code == bloberror.BlobNotFound || code == bloberror.ConditionNotMet {
						require.NoError(t, err)
					} else {
						require.ErrorIs(t, err, failure)
					}
				})
			}
		}
	}
}

func TestProcessorRunsAssignedPartitionsConcurrently(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	started := make(chan string, 2)
	clients := make(chan processorPartitionClient, 2)
	var partitions []*processorTestPartition
	for _, id := range []string{"0", "3"} {
		partition := &processorTestPartition{id: id, receive: func(ctx context.Context) ([]*azeventhubs.ReceivedEventData, error) {
			started <- id
			<-ctx.Done()
			return nil, ctx.Err()
		}}
		partitions = append(partitions, partition)
		clients <- partition
	}
	processor := processorTestProcessor{clients: clients}
	handler := getEventHubEventHandler(t, &mockBlobClient{})
	done := make(chan error, 1)
	go func() { done <- handler.runProcessor(ctx, processor) }()
	var assigned []string
	for range partitions {
		select {
		case id := <-started:
			assigned = append(assigned, id)
		case <-time.After(5 * time.Second):
			t.Fatal("assigned partitions did not start concurrently")
		}
	}
	assert.ElementsMatch(t, []string{"0", "3"}, assigned)
	cancel()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("processor did not stop")
	}
	for _, partition := range partitions {
		assert.Equal(t, 1, partition.closes)
	}
}

func TestProcessorFailureCancelsWorkers(t *testing.T) {
	failure := errors.New("checkpoint store unavailable")
	processor := processorTestProcessor{run: func(context.Context) error { return failure }}
	handler := getEventHubEventHandler(t, &mockBlobClient{})
	require.ErrorIs(t, handler.runProcessor(t.Context(), processor), failure)
}

func TestCheckpointReadFailureStopsProcessor(t *testing.T) {
	failure := errors.New("checkpoint storage unavailable")
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	store := &recoveringCheckpointStore{
		CheckpointStore: &checkpointReadTestStore{list: func() ([]azeventhubs.Checkpoint, error) { return nil, failure }},
		cancel:          cancel,
	}
	started := make(chan struct{})
	partition := &processorTestPartition{receive: func(ctx context.Context) ([]*azeventhubs.ReceivedEventData, error) {
		close(started)
		<-ctx.Done()
		return nil, ctx.Err()
	}}
	clients := make(chan processorPartitionClient, 1)
	clients <- partition
	processor := processorTestProcessor{
		clients: clients,
		run: func(ctx context.Context) error {
			<-started
			_, err := store.ListCheckpoints(ctx, "namespace", "hub", "group", nil)
			assert.ErrorIs(t, err, failure)
			// The SDK swallows this error without stopping Run. The store must
			// cancel the processor, including readers on its other partitions.
			<-ctx.Done()
			return nil
		},
	}
	handler := getEventHubEventHandler(t, &mockBlobClient{})
	done := make(chan error, 1)
	go func() { done <- handler.runProcessor(ctx, processor) }()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("checkpoint read failure left the processor running")
	}
	require.ErrorIs(t, context.Cause(ctx), failure)
	assert.Equal(t, 1, partition.closes)

	// The next processor has its own context and can use the recovered store.
	retryCtx, retryCancel := context.WithCancelCause(t.Context())
	defer retryCancel(nil)
	expected := []azeventhubs.Checkpoint{{PartitionID: "0"}}
	recovered := &recoveringCheckpointStore{
		CheckpointStore: &checkpointReadTestStore{list: func() ([]azeventhubs.Checkpoint, error) { return expected, nil }},
		cancel:          retryCancel,
	}
	got, err := recovered.ListCheckpoints(retryCtx, "namespace", "hub", "group", nil)
	require.NoError(t, err)
	assert.Equal(t, expected, got)
	require.NoError(t, retryCtx.Err())
}

type checkpointReadTestStore struct {
	azeventhubs.CheckpointStore
	list func() ([]azeventhubs.Checkpoint, error)
}

func (s *checkpointReadTestStore) ListCheckpoints(context.Context, string, string, string, *azeventhubs.ListCheckpointsOptions) ([]azeventhubs.Checkpoint, error) {
	return s.list()
}

func blobNotification(sequence int64, names ...string) *azeventhubs.ReceivedEventData {
	var body bytes.Buffer
	body.WriteByte('[')
	for i, name := range names {
		if i > 0 {
			body.WriteByte(',')
		}
		fmt.Fprintf(&body, `{"id":"event-%s","subject":"/blobServices/default/containers/logs/blobs/%s","eventType":"Microsoft.Storage.BlobCreated"}`, name, name)
	}
	body.WriteByte(']')
	event := getEventHubEvent(body.Bytes())
	event.SequenceNumber = sequence
	return event
}

type processorTestBlobs struct {
	read          func(context.Context, string, string) (*blobDownload, error)
	delete        func(context.Context, string, string) error
	deleteVersion func(context.Context, string, string, azcore.ETag) error
}

func (b *processorTestBlobs) readBlob(ctx context.Context, container, name string) (*blobDownload, error) {
	return b.read(ctx, container, name)
}

func (b *processorTestBlobs) deleteBlob(ctx context.Context, container, name string) error {
	return b.delete(ctx, container, name)
}

func (b *processorTestBlobs) deleteBlobVersion(ctx context.Context, container, name string, etag azcore.ETag) error {
	if b.deleteVersion != nil {
		return b.deleteVersion(ctx, container, name, etag)
	}
	return b.delete(ctx, container, name)
}

func (*processorTestBlobs) listBlobs(context.Context, string) ([]string, error) {
	panic("unexpected polling")
}

func (*processorTestBlobs) markDecodeFailed(context.Context, string, string, *blobDownload) error {
	panic("unexpected decode failure marker in Event Hub mode")
}

type processorTestPartition struct {
	id         string
	receive    func(context.Context) ([]*azeventhubs.ReceivedEventData, error)
	checkpoint func(context.Context, *azeventhubs.ReceivedEventData) error
	closes     int
}

func (p *processorTestPartition) PartitionID() string { return p.id }

func (p *processorTestPartition) ReceiveEvents(ctx context.Context, _ int, _ *azeventhubs.ReceiveEventsOptions) ([]*azeventhubs.ReceivedEventData, error) {
	return p.receive(ctx)
}

func (p *processorTestPartition) UpdateCheckpoint(ctx context.Context, event *azeventhubs.ReceivedEventData, _ *azeventhubs.UpdateCheckpointOptions) error {
	return p.checkpoint(ctx, event)
}

func (p *processorTestPartition) Close(context.Context) error {
	p.closes++
	return nil
}

type processorTestProcessor struct {
	clients <-chan processorPartitionClient
	run     func(context.Context) error
}

func (p processorTestProcessor) Run(ctx context.Context) error {
	if p.run != nil {
		return p.run(ctx)
	}
	<-ctx.Done()
	return nil
}

func (p processorTestProcessor) NextPartitionClient(ctx context.Context) processorPartitionClient {
	select {
	case client := <-p.clients:
		return client
	case <-ctx.Done():
		return nil
	}
}

// These tests invoke the partition worker directly; checkpoint I/O belongs to its client.
