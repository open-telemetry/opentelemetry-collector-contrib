// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package azureblobreceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/azureblobreceiver"

import (
	"context"
	"errors"
	"fmt"

	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/Azure/azure-sdk-for-go/sdk/messaging/azeventhubs/v2"
	"github.com/Azure/azure-sdk-for-go/sdk/messaging/azeventhubs/v2/checkpoints"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/receiver"
	"go.opentelemetry.io/collector/receiver/xreceiver"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/sharedcomponent"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/azureblobreceiver/internal/metadata"
)

const (
	logsContainerName   = "logs"
	tracesContainerName = "traces"
	defaultCloud        = AzureCloudType
)

var errUnexpectedConfigurationType = errors.New("failed to cast configuration to Azure Blob Config")

type blobReceiverFactory struct {
	receivers *sharedcomponent.SharedComponents
}

// NewFactory returns a factory for Azure Blob receiver.
func NewFactory() receiver.Factory {
	f := &blobReceiverFactory{
		receivers: sharedcomponent.NewSharedComponents(),
	}

	return xreceiver.NewFactory(
		metadata.Type,
		f.createDefaultConfig,
		xreceiver.WithTraces(f.createTracesReceiver, metadata.TracesStability),
		xreceiver.WithLogs(f.createLogsReceiver, metadata.LogsStability),
		xreceiver.WithDeprecatedTypeAlias(metadata.DeprecatedType),
	)
}

func (*blobReceiverFactory) createDefaultConfig() component.Config {
	return &Config{
		Logs:           LogsConfig{ContainerName: logsContainerName, Encoding: EncodingOTLPJSON},
		Traces:         TracesConfig{ContainerName: tracesContainerName, Encoding: EncodingOTLPJSON},
		Authentication: ConnectionStringAuth,
		Cloud:          defaultCloud,
	}
}

func (f *blobReceiverFactory) createLogsReceiver(
	_ context.Context,
	set receiver.Settings,
	cfg component.Config,
	nextConsumer consumer.Logs,
) (receiver.Logs, error) {
	receiver, err := f.getReceiver(set, cfg)
	if err != nil {
		set.Logger.Error(err.Error())
		return nil, err
	}

	logsReceiver, ok := receiver.(logsDataConsumer)
	if !ok {
		return nil, fmt.Errorf("unexpected receiver type %T", receiver)
	}
	logsReceiver.setNextLogsConsumer(nextConsumer)

	return receiver, nil
}

func (f *blobReceiverFactory) createTracesReceiver(
	_ context.Context,
	set receiver.Settings,
	cfg component.Config,
	nextConsumer consumer.Traces,
) (receiver.Traces, error) {
	receiver, err := f.getReceiver(set, cfg)
	if err != nil {
		set.Logger.Error(err.Error())
		return nil, err
	}

	tracesReceiver, ok := receiver.(tracesDataConsumer)
	if !ok {
		return nil, fmt.Errorf("unexpected receiver type %T", receiver)
	}
	tracesReceiver.setNextTracesConsumer(nextConsumer)
	return receiver, nil
}

func (f *blobReceiverFactory) getReceiver(
	set receiver.Settings,
	cfg component.Config,
) (component.Component, error) {
	var err error
	r := f.receivers.GetOrAdd(cfg, func() component.Component {
		receiverConfig, ok := cfg.(*Config)

		if !ok {
			err = errUnexpectedConfigurationType
			return nil
		}

		var beh eventHandler
		beh, err = f.getEventHandler(receiverConfig, set.Logger)
		if err != nil {
			return nil
		}

		var receiver component.Component
		receiver, err = newReceiver(set, beh, receiverConfig.Logs.Encoding, receiverConfig.Traces.Encoding, receiverConfig.Compression)
		return receiver
	})

	if err != nil {
		return nil, err
	}

	return r.Unwrap(), err
}

func (*blobReceiverFactory) getEventHandler(cfg *Config, logger *zap.Logger) (eventHandler, error) {
	var bc *azureBlobClient
	var err error

	switch cfg.Authentication {
	case ConnectionStringAuth:
		bc, err = newBlobClientFromConnectionString(string(cfg.ConnectionString), logger)
		if err != nil {
			return nil, err
		}
	case ServicePrincipalAuth:
		cred, err := azidentity.NewClientSecretCredential(cfg.ServicePrincipal.TenantID, cfg.ServicePrincipal.ClientID, string(cfg.ServicePrincipal.ClientSecret), nil)
		if err != nil {
			return nil, err
		}
		bc, err = newBlobClientFromCredential(cfg.StorageAccountURL, cred, logger)
		if err != nil {
			return nil, err
		}
	case DefaultAuth:
		cred, err := azidentity.NewDefaultAzureCredential(nil)
		if err != nil {
			return nil, err
		}
		bc, err = newBlobClientFromCredential(cfg.StorageAccountURL, cred, logger)
		if err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("unknown authentication %v", cfg.Authentication)
	}

	// If Event Hub is not configured, use the Blob Event Handler
	if cfg.EventHub.EndPoint == "" {
		return newBlobEventHandler(cfg.Logs.ContainerName, cfg.Traces.ContainerName, bc, logger), nil
	}
	handler := newEventHubEventHandler(string(cfg.EventHub.EndPoint), cfg.Logs.ContainerName, cfg.Traces.ContainerName, bc, logger)
	if cfg.EventHub.ConsumerGroup != "" {
		handler.consumerGroup = cfg.EventHub.ConsumerGroup
	}
	if store := cfg.EventHub.BlobCheckpointStore; store != nil {
		connection, parseErr := azeventhubs.ParseConnectionString(string(cfg.EventHub.EndPoint))
		if parseErr != nil {
			return nil, fmt.Errorf("failed to parse Event Hub connection string: %w", parseErr)
		}
		if connection.EntityPath == nil || *connection.EntityPath == "" {
			return nil, errors.New("Event Hub connection string must include EntityPath")
		}
		container := bc.serviceClient.ServiceClient().NewContainerClient(store.ContainerName)
		checkpointStore, storeErr := checkpoints.NewBlobStore(container, nil)
		if storeErr != nil {
			return nil, fmt.Errorf("failed to create checkpoint store: %w", storeErr)
		}
		handler.checkpointStore = checkpointStore
		handler.completionStore = &azureBlobCompletionStore{
			container: container,
			prefix:    fmt.Sprintf("completed/%s/%s/%s/", connection.FullyQualifiedNamespace, *connection.EntityPath, handler.consumerGroup),
		}
		handler.ignoreMissingBlobs = cfg.EventHub.IgnoreMissingBlobs
	}
	return handler, nil
}
