// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package azureblobreceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/azureblobreceiver"

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/messaging/azeventhubs/v2"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/bloberror"
	"go.uber.org/zap"
)

type eventHubEventHandler struct {
	blobClient               blobClient
	logsDataConsumer         logsDataConsumer
	tracesDataConsumer       tracesDataConsumer
	logsContainerName        string
	tracesContainerName      string
	eventHubConnectionString string
	hub                      *azeventhubs.ConsumerClient
	logger                   *zap.Logger
	wg                       sync.WaitGroup
	cancelFunc               context.CancelFunc

	pollRate           int
	maxPollEvents      int
	consumerGroup      string
	checkpointStore    azeventhubs.CheckpointStore
	ignoreMissingBlobs bool
}

var _ eventHandler = (*eventHubEventHandler)(nil)

const (
	blobCreatedEventType = "Microsoft.Storage.BlobCreated"
)

func (p *eventHubEventHandler) run(ctx context.Context) error {
	if p.hub != nil {
		return nil
	}

	// The event hub name is empty because it's extracted from the connection string's EntityPath.
	// The consumer group "$Default" is the default consumer group for Event Hubs.
	hub, err := azeventhubs.NewConsumerClientFromConnectionString(
		p.eventHubConnectionString,
		"",
		p.consumerGroup,
		&azeventhubs.ConsumerClientOptions{},
	)
	if err != nil {
		return err
	}

	p.hub = hub
	if p.checkpointStore != nil {
		processorCtx, cancel := context.WithCancel(ctx)
		p.cancelFunc = cancel
		p.wg.Go(func() {
			p.runCoordinated(processorCtx)
		})
		return nil
	}

	runtimeInfo, err := hub.GetEventHubProperties(ctx, &azeventhubs.GetEventHubPropertiesOptions{})
	if err != nil {
		return err
	}

	startAtLatest := true
	pcCtx, cancelFunc := context.WithCancel(ctx)
	p.cancelFunc = cancelFunc
	for _, partitionID := range runtimeInfo.PartitionIDs {
		p.wg.Add(1)
		pc, err := p.hub.NewPartitionClient(partitionID, &azeventhubs.PartitionClientOptions{
			StartPosition: azeventhubs.StartPosition{
				Latest: &startAtLatest,
			},
		})
		if err != nil {
			p.logger.Error("error creating partition client", zap.Error(err))
			return err
		}
		go p.receiveEvents(pcCtx, pc, p.newMessageHandler)
	}

	return nil
}

func (p *eventHubEventHandler) receiveEvents(
	ctx context.Context,
	pc *azeventhubs.PartitionClient,
	handler func(ctx context.Context, event *azeventhubs.ReceivedEventData) error,
) {
	defer p.wg.Done()
	defer pc.Close(ctx)
	defer p.logger.Info("partition client closed")

	for {
		if ctx.Err() != nil {
			return
		}

		timeoutCtx, cancelCtx := context.WithTimeout(
			ctx,
			time.Second*time.Duration(p.pollRate),
		)
		events, err := pc.ReceiveEvents(timeoutCtx, p.maxPollEvents, &azeventhubs.ReceiveEventsOptions{})
		cancelCtx()
		if err != nil && !errors.Is(err, context.DeadlineExceeded) {
			p.logger.Error(
				"error receiving events from partition",
				zap.Error(err),
			)
		}

		for _, event := range events {
			if handlerErr := handler(ctx, event); handlerErr != nil {
				p.logger.Error("error handling event", zap.Error(handlerErr))
			}
		}
	}
}

func (p *eventHubEventHandler) newMessageHandler(ctx context.Context, event *azeventhubs.ReceivedEventData) error {
	type eventData struct {
		Topic           string
		Subject         string
		EventType       string
		ID              string
		Data            map[string]any
		DataVersion     string
		MetadataVersion string
		EventTime       string
	}
	var eventDataSlice []eventData
	marshalErr := json.Unmarshal(event.Body, &eventDataSlice)
	if marshalErr != nil {
		return marshalErr
	}
	if len(eventDataSlice) == 0 {
		return errors.New("event hub message contains no events")
	}

	for _, entry := range eventDataSlice {
		if entry.EventType != blobCreatedEventType {
			continue
		}
		containerName, blobName, err := parseBlobSubject(entry.Subject)
		if err != nil {
			return err
		}
		if err := p.processBlobCreatedEventType(ctx, containerName, blobName); err != nil {
			return err
		}
	}
	return nil
}

// parseBlobSubject extracts the container and blob names from a blob event
// subject of the form "/blobServices/default/containers/{container}/blobs/{blob}".
func parseBlobSubject(subject string) (containerName, blobName string, err error) {
	_, afterContainers, found := strings.Cut(subject, "/containers/")
	if !found {
		return "", "", fmt.Errorf("unexpected blob event subject %q: missing %q", subject, "/containers/")
	}
	containerName, afterContainer, _ := strings.Cut(afterContainers, "/")
	blobName, found = strings.CutPrefix(afterContainer, "blobs/")
	if !found || containerName == "" || blobName == "" {
		return "", "", fmt.Errorf("unexpected blob event subject %q: missing container or blob name", subject)
	}
	return containerName, blobName, nil
}

func (p *eventHubEventHandler) processBlobCreatedEventType(ctx context.Context, containerName, blobName string) error {
	var consume func(context.Context, io.Reader) error
	switch containerName {
	case p.logsContainerName:
		if p.logsDataConsumer != nil {
			consume = p.logsDataConsumer.consumeLogs
		}
	case p.tracesContainerName:
		if p.tracesDataConsumer != nil {
			consume = p.tracesDataConsumer.consumeTraces
		}
	default:
		p.logger.Debug("Unknown container name", zap.String("containerName", containerName))
		return nil
	}

	if consume == nil {
		return nil
	}

	blobData, err := p.blobClient.readBlob(ctx, containerName, blobName)
	if err != nil {
		if p.ignoreMissingBlobs && bloberror.HasCode(err, bloberror.BlobNotFound) {
			p.logger.Warn("Skipping notification for missing blob", zap.String("container", containerName), zap.String("blob", blobName))
			return nil
		}
		return err
	}

	defer blobData.Close()

	if err := consume(ctx, blobData); err != nil {
		return err
	}

	if err := p.blobClient.deleteBlob(ctx, containerName, blobName); err != nil {
		if p.checkpointStore != nil {
			if p.ignoreMissingBlobs && bloberror.HasCode(err, bloberror.BlobNotFound) {
				return nil
			}
			return err
		}
		p.logger.Error("failed to delete blob", zap.String("container", containerName), zap.String("blob", blobName), zap.Error(err))
	}
	return nil
}

func (p *eventHubEventHandler) close(ctx context.Context) error {
	if p.cancelFunc != nil {
		p.cancelFunc()
	}
	// Wait for all partition receiver goroutines to finish
	p.wg.Wait()
	if p.hub != nil {
		err := p.hub.Close(ctx)
		if err != nil {
			return err
		}
		p.hub = nil
	}
	return nil
}

func (p *eventHubEventHandler) setLogsDataConsumer(logsDataConsumer logsDataConsumer) {
	p.logsDataConsumer = logsDataConsumer
}

func (p *eventHubEventHandler) setTracesDataConsumer(tracesDataConsumer tracesDataConsumer) {
	p.tracesDataConsumer = tracesDataConsumer
}

func newEventHubEventHandler(eventHubConnectionString, logsContainerName, tracesContainerName string, blobClient blobClient, logger *zap.Logger) *eventHubEventHandler {
	return &eventHubEventHandler{
		blobClient:               blobClient,
		logsContainerName:        logsContainerName,
		tracesContainerName:      tracesContainerName,
		eventHubConnectionString: eventHubConnectionString,
		logger:                   logger,

		pollRate:      5,
		maxPollEvents: 100,
		consumerGroup: "$Default",
	}
}
