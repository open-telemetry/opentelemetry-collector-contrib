// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package receivercreator // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/receivercreator"

import (
	"context"

	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/consumer/xconsumer"
	"go.opentelemetry.io/collector/receiver"
	"go.opentelemetry.io/collector/receiver/xreceiver"
	conventions "go.opentelemetry.io/otel/semconv/v1.43.0"

	"github.com/open-telemetry/opentelemetry-collector-contrib/extension/observer"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/sharedcomponent"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/receivercreator/internal/metadata"
)

// This file implements factory for receiver_creator. A receiver_creator can create other receivers at runtime.

var receivers = sharedcomponent.NewSharedComponents()

// NewFactory creates a factory for receiver creator.
func NewFactory() receiver.Factory {
	return xreceiver.NewFactory(
		metadata.Type,
		createDefaultConfig,
		xreceiver.WithLogs(createLogsReceiver, metadata.LogsStability),
		xreceiver.WithMetrics(createMetricsReceiver, metadata.MetricsStability),
		xreceiver.WithTraces(createTracesReceiver, metadata.TracesStability),
		xreceiver.WithProfiles(createProfilesReceiver, metadata.ProfilesStability),
	)
}

func createDefaultConfig() component.Config {
	return &Config{
		Discovery: DiscoveryConfig{
			DefaultFileLogConfig: userConfigMap{
				"include_file_path": true,
				"include_file_name": false,
				"operators":         []any{map[string]any{"id": "container-parser", "type": "container"}},
			},
		},
		ResourceAttributes: resourceAttributes{
			observer.PodType: map[string]string{
				string(conventions.K8SPodNameKey):       "`name`",
				string(conventions.K8SPodUIDKey):        "`uid`",
				string(conventions.K8SNamespaceNameKey): "`namespace`",
			},
			observer.K8sServiceType: map[string]string{
				string(conventions.K8SNamespaceNameKey): "`namespace`",
			},
			observer.K8sIngressType: map[string]string{
				string(conventions.K8SNamespaceNameKey): "`namespace`",
			},
			observer.K8sEndpointSliceType: map[string]string{
				string(conventions.K8SServiceNameKey):   "`service.name`",
				string(conventions.K8SServiceUIDKey):    "`service.uid`",
				string(conventions.K8SNamespaceNameKey): "`namespace`",
				string(conventions.K8SPodNameKey):       "`pod.name`",
				string(conventions.K8SPodUIDKey):        "`pod.uid`",
			},
			observer.PortType: map[string]string{
				string(conventions.K8SPodNameKey):         "`pod.name`",
				string(conventions.K8SPodUIDKey):          "`pod.uid`",
				string(conventions.K8SNamespaceNameKey):   "`pod.namespace`",
				string(conventions.K8SContainerNameKey):   "`container_name`",
				string(conventions.ContainerIDKey):        "`container_id`",
				string(conventions.ContainerImageNameKey): "`container_image`",
			},
			observer.PodContainerType: map[string]string{
				string(conventions.K8SPodNameKey):         "`pod.name`",
				string(conventions.K8SPodUIDKey):          "`pod.uid`",
				string(conventions.K8SNamespaceNameKey):   "`pod.namespace`",
				string(conventions.K8SContainerNameKey):   "`container_name`",
				string(conventions.ContainerIDKey):        "`container_id`",
				string(conventions.ContainerImageNameKey): "`container_image`",
			},
			observer.ContainerType: map[string]string{
				string(conventions.ContainerNameKey):      "`name`",
				string(conventions.ContainerImageNameKey): "`image`",
			},
			observer.K8sNodeType: map[string]string{
				string(conventions.K8SNodeNameKey): "`name`",
				string(conventions.K8SNodeUIDKey):  "`uid`",
			},
		},
		receiverTemplates: map[string]receiverTemplate{},
	}
}

func createLogsReceiver(
	_ context.Context,
	params receiver.Settings,
	cfg component.Config,
	consumer consumer.Logs,
) (receiver.Logs, error) {
	r := receivers.GetOrAdd(cfg, func() component.Component {
		return newReceiverCreator(params, cfg.(*Config))
	})
	r.Component.(*receiverCreator).nextLogsConsumer = consumer
	return r, nil
}

func createMetricsReceiver(
	_ context.Context,
	params receiver.Settings,
	cfg component.Config,
	consumer consumer.Metrics,
) (receiver.Metrics, error) {
	r := receivers.GetOrAdd(cfg, func() component.Component {
		return newReceiverCreator(params, cfg.(*Config))
	})
	r.Component.(*receiverCreator).nextMetricsConsumer = consumer
	return r, nil
}

func createTracesReceiver(
	_ context.Context,
	params receiver.Settings,
	cfg component.Config,
	consumer consumer.Traces,
) (receiver.Traces, error) {
	r := receivers.GetOrAdd(cfg, func() component.Component {
		return newReceiverCreator(params, cfg.(*Config))
	})
	r.Component.(*receiverCreator).nextTracesConsumer = consumer
	return r, nil
}

func createProfilesReceiver(
	_ context.Context,
	params receiver.Settings,
	cfg component.Config,
	consumer xconsumer.Profiles,
) (xreceiver.Profiles, error) {
	r := receivers.GetOrAdd(cfg, func() component.Component {
		return newReceiverCreator(params, cfg.(*Config))
	})
	r.Component.(*receiverCreator).nextProfilesConsumer = consumer
	return r, nil
}
