// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package k8sattributesprocessor // import "github.com/open-telemetry/opentelemetry-collector-contrib/processor/k8sattributesprocessor"

import (
	"context"
	"time"

	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/consumer/xconsumer"
	"go.opentelemetry.io/collector/processor"
	"go.opentelemetry.io/collector/processor/processorhelper"
	"go.opentelemetry.io/collector/processor/processorhelper/xprocessorhelper"
	"go.opentelemetry.io/collector/processor/xprocessor"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/k8sconfig"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/sharedcomponent"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/k8sattributesprocessor/internal/kube"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/k8sattributesprocessor/internal/metadata"
)

var (
	kubeClientProvider   = kube.ClientProvider(nil)
	consumerCapabilities = consumer.Capabilities{MutatesData: true}
	defaultExcludes      = ExcludeConfig{Pods: []ExcludePodConfig{{Name: "jaeger-agent"}, {Name: "jaeger-collector"}}}
	processors           = sharedcomponent.NewSharedComponents()
)

// NewFactory returns a new factory for the k8s processor.
func NewFactory() processor.Factory {
	return xprocessor.NewFactory(
		metadata.Type,
		createDefaultConfig,
		xprocessor.WithTraces(createTracesProcessor, metadata.TracesStability),
		xprocessor.WithMetrics(createMetricsProcessor, metadata.MetricsStability),
		xprocessor.WithLogs(createLogsProcessor, metadata.LogsStability),
		xprocessor.WithProfiles(createProfilesProcessor, metadata.ProfilesStability),
		xprocessor.WithDeprecatedTypeAlias(metadata.DeprecatedType),
	)
}

func createDefaultConfig() component.Config {
	return &Config{
		APIConfig: k8sconfig.APIConfig{AuthType: k8sconfig.AuthTypeServiceAccount},
		Exclude:   defaultExcludes,
		Extract: ExtractConfig{
			Metadata: enabledAttributes(),
		},
		WaitForMetadataTimeout: 10 * time.Second,
		WaitOnMissNegativeTTL:  10 * time.Second,
		WaitOnMissMaxWaiters:   100,
		WatchSyncPeriod:        5 * time.Minute,
		PodDeleteGracePeriod:   120 * time.Second,
		Kubelet: KubeletConfig{
			PollInterval:   10 * time.Second,
			RequestTimeout: 10 * time.Second,
		},
	}
}

func createTracesProcessor(
	ctx context.Context,
	params processor.Settings,
	cfg component.Config,
	next consumer.Traces,
) (processor.Traces, error) {
	if !metadata.ProcessorK8sattributesShareProcessorBetweenPipelinesFeatureGate.IsEnabled() {
		return createTracesProcessorWithOptions(ctx, params, cfg, next)
	}
	sc := processors.GetOrAdd(cfg, func() component.Component {
		return createKubernetesProcessor(params, cfg)
	})
	kp := sc.Unwrap().(*kubernetesprocessor)

	return processorhelper.NewTraces(
		ctx,
		params,
		cfg,
		next,
		kp.processTraces,
		processorhelper.WithCapabilities(consumerCapabilities),
		processorhelper.WithStart(sc.Start),
		processorhelper.WithShutdown(sc.Shutdown),
	)
}

func createLogsProcessor(
	ctx context.Context,
	params processor.Settings,
	cfg component.Config,
	nextLogsConsumer consumer.Logs,
) (processor.Logs, error) {
	if !metadata.ProcessorK8sattributesShareProcessorBetweenPipelinesFeatureGate.IsEnabled() {
		return createLogsProcessorWithOptions(ctx, params, cfg, nextLogsConsumer)
	}
	sc := processors.GetOrAdd(cfg, func() component.Component {
		return createKubernetesProcessor(params, cfg)
	})
	kp := sc.Unwrap().(*kubernetesprocessor)

	return processorhelper.NewLogs(
		ctx,
		params,
		cfg,
		nextLogsConsumer,
		kp.processLogs,
		processorhelper.WithCapabilities(consumerCapabilities),
		processorhelper.WithStart(sc.Start),
		processorhelper.WithShutdown(sc.Shutdown),
	)
}

func createMetricsProcessor(
	ctx context.Context,
	params processor.Settings,
	cfg component.Config,
	nextMetricsConsumer consumer.Metrics,
) (processor.Metrics, error) {
	if !metadata.ProcessorK8sattributesShareProcessorBetweenPipelinesFeatureGate.IsEnabled() {
		return createMetricsProcessorWithOptions(ctx, params, cfg, nextMetricsConsumer)
	}
	sc := processors.GetOrAdd(cfg, func() component.Component {
		return createKubernetesProcessor(params, cfg)
	})
	kp := sc.Unwrap().(*kubernetesprocessor)

	return processorhelper.NewMetrics(
		ctx,
		params,
		cfg,
		nextMetricsConsumer,
		kp.processMetrics,
		processorhelper.WithCapabilities(consumerCapabilities),
		processorhelper.WithStart(sc.Start),
		processorhelper.WithShutdown(sc.Shutdown),
	)
}

func createProfilesProcessor(
	ctx context.Context,
	params processor.Settings,
	cfg component.Config,
	nextProfilesConsumer xconsumer.Profiles,
) (xprocessor.Profiles, error) {
	if !metadata.ProcessorK8sattributesShareProcessorBetweenPipelinesFeatureGate.IsEnabled() {
		return createProfilesProcessorWithOptions(ctx, params, cfg, nextProfilesConsumer)
	}
	sc := processors.GetOrAdd(cfg, func() component.Component {
		return createKubernetesProcessor(params, cfg)
	})
	kp := sc.Unwrap().(*kubernetesprocessor)

	return xprocessorhelper.NewProfiles(
		ctx,
		params,
		cfg,
		nextProfilesConsumer,
		kp.processProfiles,
		xprocessorhelper.WithCapabilities(consumerCapabilities),
		xprocessorhelper.WithStart(sc.Start),
		xprocessorhelper.WithShutdown(sc.Shutdown),
	)
}

func createTracesProcessorWithOptions(
	ctx context.Context,
	set processor.Settings,
	cfg component.Config,
	next consumer.Traces,
	options ...option,
) (processor.Traces, error) {
	kp := createKubernetesProcessor(set, cfg, options...)

	return processorhelper.NewTraces(
		ctx,
		set,
		cfg,
		next,
		kp.processTraces,
		processorhelper.WithCapabilities(consumerCapabilities),
		processorhelper.WithStart(kp.Start),
		processorhelper.WithShutdown(kp.Shutdown),
	)
}

func createMetricsProcessorWithOptions(
	ctx context.Context,
	set processor.Settings,
	cfg component.Config,
	nextMetricsConsumer consumer.Metrics,
	options ...option,
) (processor.Metrics, error) {
	kp := createKubernetesProcessor(set, cfg, options...)

	return processorhelper.NewMetrics(
		ctx,
		set,
		cfg,
		nextMetricsConsumer,
		kp.processMetrics,
		processorhelper.WithCapabilities(consumerCapabilities),
		processorhelper.WithStart(kp.Start),
		processorhelper.WithShutdown(kp.Shutdown),
	)
}

func createLogsProcessorWithOptions(
	ctx context.Context,
	set processor.Settings,
	cfg component.Config,
	nextLogsConsumer consumer.Logs,
	options ...option,
) (processor.Logs, error) {
	kp := createKubernetesProcessor(set, cfg, options...)

	return processorhelper.NewLogs(
		ctx,
		set,
		cfg,
		nextLogsConsumer,
		kp.processLogs,
		processorhelper.WithCapabilities(consumerCapabilities),
		processorhelper.WithStart(kp.Start),
		processorhelper.WithShutdown(kp.Shutdown),
	)
}

func createProfilesProcessorWithOptions(
	ctx context.Context,
	set processor.Settings,
	cfg component.Config,
	nextProfilesConsumer xconsumer.Profiles,
	options ...option,
) (xprocessor.Profiles, error) {
	kp := createKubernetesProcessor(set, cfg, options...)

	return xprocessorhelper.NewProfiles(
		ctx,
		set,
		cfg,
		nextProfilesConsumer,
		kp.processProfiles,
		xprocessorhelper.WithCapabilities(consumerCapabilities),
		xprocessorhelper.WithStart(kp.Start),
		xprocessorhelper.WithShutdown(kp.Shutdown),
	)
}

func createKubernetesProcessor(
	params processor.Settings,
	cfg component.Config,
	options ...option,
) *kubernetesprocessor {
	telemetry, err := metadata.NewTelemetryBuilder(params.TelemetrySettings)
	if err != nil {
		params.Logger.Error("failed to create telemetry builder", zap.Error(err))
	}

	kp := &kubernetesprocessor{
		logger:            params.Logger,
		cfg:               cfg,
		options:           options,
		telemetrySettings: params.TelemetrySettings,
		telemetry:         telemetry,
	}

	return kp
}

func createProcessorOpts(cfg component.Config) []option {
	oCfg := cfg.(*Config)
	var opts []option
	if oCfg.Passthrough {
		opts = append(opts, withPassthrough())
	}

	// extraction rules
	opts = append(opts,
		withExtractMetadata(oCfg.Extract.Metadata...),
		withExtractLabels(oCfg.Extract.Labels...),
		withExtractAnnotations(oCfg.Extract.Annotations...),
		withOtelAnnotations(oCfg.Extract.OtelAnnotations),
		// filters
		withFilterNode(oCfg.Filter.Node, oCfg.Filter.NodeFromEnvVar),
		withFilterNamespace(oCfg.Filter.Namespace),
		withFilterLabels(oCfg.Filter.Labels...),
		withFilterFields(oCfg.Filter.Fields...),
		withAPIConfig(oCfg.APIConfig),
		withExtractPodAssociations(oCfg.Association...),
		withExcludes(oCfg.Exclude),
		withWaitForMetadataTimeout(oCfg.WaitForMetadataTimeout),
		withWaitOnMiss(oCfg.WaitOnMissTimeout, oCfg.WaitOnMissNegativeTTL, oCfg.WaitOnMissMaxWaiters),
		withWatchSyncPeriod(oCfg.WatchSyncPeriod),
		withPodDeleteGracePeriod(oCfg.PodDeleteGracePeriod),
		withKubeletConfig(oCfg.Kubelet))

	if oCfg.WaitForMetadata {
		opts = append(opts, withWaitForMetadata(true))
	}

	return opts
}
