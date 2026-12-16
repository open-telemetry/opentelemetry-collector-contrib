// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package resourcedetectionprocessor // import "github.com/open-telemetry/opentelemetry-collector-contrib/processor/resourcedetectionprocessor"

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/config/confighttp"
	"go.opentelemetry.io/collector/config/configretry"
	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/consumer/xconsumer"
	"go.opentelemetry.io/collector/processor"
	"go.opentelemetry.io/collector/processor/processorhelper"
	"go.opentelemetry.io/collector/processor/processorhelper/xprocessorhelper"
	"go.opentelemetry.io/collector/processor/xprocessor"
	conventions "go.opentelemetry.io/otel/semconv/v1.43.0"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/resourcedetectionprocessor/internal"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/resourcedetectionprocessor/internal/akamai"
	alibabaecs "github.com/open-telemetry/opentelemetry-collector-contrib/processor/resourcedetectionprocessor/internal/alibaba/ecs"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/resourcedetectionprocessor/internal/aws/ec2"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/resourcedetectionprocessor/internal/aws/ecs"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/resourcedetectionprocessor/internal/aws/eks"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/resourcedetectionprocessor/internal/aws/elasticbeanstalk"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/resourcedetectionprocessor/internal/aws/lambda"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/resourcedetectionprocessor/internal/azure"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/resourcedetectionprocessor/internal/azure/aks"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/resourcedetectionprocessor/internal/azure/appservice"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/resourcedetectionprocessor/internal/azure/containerapps"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/resourcedetectionprocessor/internal/azure/functions"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/resourcedetectionprocessor/internal/consul"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/resourcedetectionprocessor/internal/digitalocean"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/resourcedetectionprocessor/internal/docker"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/resourcedetectionprocessor/internal/dynatrace"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/resourcedetectionprocessor/internal/env"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/resourcedetectionprocessor/internal/gcp"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/resourcedetectionprocessor/internal/heroku"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/resourcedetectionprocessor/internal/hetzner"
	ibmcloudclassic "github.com/open-telemetry/opentelemetry-collector-contrib/processor/resourcedetectionprocessor/internal/ibmcloud/classic"
	ibmcloudvpc "github.com/open-telemetry/opentelemetry-collector-contrib/processor/resourcedetectionprocessor/internal/ibmcloud/vpc"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/resourcedetectionprocessor/internal/k8sapi"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/resourcedetectionprocessor/internal/kubeadm"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/resourcedetectionprocessor/internal/metadata"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/resourcedetectionprocessor/internal/openshift"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/resourcedetectionprocessor/internal/openstack/nova"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/resourcedetectionprocessor/internal/oraclecloud"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/resourcedetectionprocessor/internal/scaleway"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/resourcedetectionprocessor/internal/sdkbridge"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/resourcedetectionprocessor/internal/system"
	tencentcvm "github.com/open-telemetry/opentelemetry-collector-contrib/processor/resourcedetectionprocessor/internal/tencent/cvm"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/resourcedetectionprocessor/internal/upcloud"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/resourcedetectionprocessor/internal/vultr"
)

var consumerCapabilities = consumer.Capabilities{MutatesData: true}

type factory struct {
	resourceProviderFactory *internal.ResourceProviderFactory
	compiledDetectors       []string

	// providers stores a provider for each named processor that
	// may a different set of detectors configured.
	providers map[component.ID]*internal.ResourceProvider
	lock      sync.Mutex
}

// NewFactory creates a new factory for ResourceDetection processor.
func NewFactory() processor.Factory {
	providerFactory := internal.NewProviderFactory(detectorFactories())
	f := &factory{
		resourceProviderFactory: providerFactory,
		compiledDetectors:       providerFactory.CompiledDetectorTypes(),
		providers:               map[component.ID]*internal.ResourceProvider{},
	}

	return xprocessor.NewFactory(
		metadata.Type,
		createDefaultConfig,
		xprocessor.WithDeprecatedTypeAlias(metadata.DeprecatedType),
		xprocessor.WithTraces(f.createTracesProcessor, metadata.TracesStability),
		xprocessor.WithMetrics(f.createMetricsProcessor, metadata.MetricsStability),
		xprocessor.WithLogs(f.createLogsProcessor, metadata.LogsStability),
		xprocessor.WithProfiles(f.createProfilesProcessor, metadata.ProfilesStability),
	)
}

// Type gets the type of the Option config created by this factory.
func (*factory) Type() component.Type {
	return metadata.Type
}

func createDefaultConfig() component.Config {
	return &Config{
		Detectors:       []string{env.TypeStr},
		ClientConfig:    defaultClientConfig(),
		Override:        true,
		DetectorConfig:  detectorCreateDefaultConfig(),
		RefreshInterval: 0,
		Retry:           defaultRetryConfig(),
		// TODO: Once issue(https://github.com/open-telemetry/opentelemetry-collector/issues/4001) gets resolved,
		//		 Set the default value of 'hostname_source' here instead of 'system' detector
	}
}

func defaultRetryConfig() configretry.BackOffConfig {
	return configretry.BackOffConfig{
		Enabled:             true,
		InitialInterval:     1 * time.Second,
		RandomizationFactor: 0.5,
		Multiplier:          2,
		MaxInterval:         30 * time.Second,
		MaxElapsedTime:      0,
	}
}

func defaultClientConfig() confighttp.ClientConfig {
	httpClientSettings := confighttp.NewDefaultClientConfig()
	httpClientSettings.Timeout = 5 * time.Second
	return httpClientSettings
}

func (f *factory) createTracesProcessor(
	ctx context.Context,
	set processor.Settings,
	cfg component.Config,
	nextConsumer consumer.Traces,
) (processor.Traces, error) {
	rdp, err := f.getResourceDetectionProcessor(set, cfg)
	if err != nil {
		return nil, err
	}

	return processorhelper.NewTraces(
		ctx,
		set,
		cfg,
		nextConsumer,
		rdp.processTraces,
		processorhelper.WithCapabilities(consumerCapabilities),
		processorhelper.WithStart(rdp.Start),
		processorhelper.WithShutdown(rdp.Shutdown),
	)
}

func (f *factory) createMetricsProcessor(
	ctx context.Context,
	set processor.Settings,
	cfg component.Config,
	nextConsumer consumer.Metrics,
) (processor.Metrics, error) {
	rdp, err := f.getResourceDetectionProcessor(set, cfg)
	if err != nil {
		return nil, err
	}

	return processorhelper.NewMetrics(
		ctx,
		set,
		cfg,
		nextConsumer,
		rdp.processMetrics,
		processorhelper.WithCapabilities(consumerCapabilities),
		processorhelper.WithStart(rdp.Start),
		processorhelper.WithShutdown(rdp.Shutdown),
	)
}

func (f *factory) createLogsProcessor(
	ctx context.Context,
	set processor.Settings,
	cfg component.Config,
	nextConsumer consumer.Logs,
) (processor.Logs, error) {
	rdp, err := f.getResourceDetectionProcessor(set, cfg)
	if err != nil {
		return nil, err
	}

	return processorhelper.NewLogs(
		ctx,
		set,
		cfg,
		nextConsumer,
		rdp.processLogs,
		processorhelper.WithCapabilities(consumerCapabilities),
		processorhelper.WithStart(rdp.Start),
		processorhelper.WithShutdown(rdp.Shutdown),
	)
}

func (f *factory) createProfilesProcessor(
	ctx context.Context,
	set processor.Settings,
	cfg component.Config,
	nextConsumer xconsumer.Profiles,
) (xprocessor.Profiles, error) {
	rdp, err := f.getResourceDetectionProcessor(set, cfg)
	if err != nil {
		return nil, err
	}

	return xprocessorhelper.NewProfiles(
		ctx,
		set,
		cfg,
		nextConsumer,
		rdp.processProfiles,
		xprocessorhelper.WithCapabilities(consumerCapabilities),
		xprocessorhelper.WithStart(rdp.Start),
		xprocessorhelper.WithShutdown(rdp.Shutdown),
	)
}

func (f *factory) getResourceDetectionProcessor(
	params processor.Settings,
	cfg component.Config,
) (*resourceDetectionProcessor, error) {
	oCfg := cfg.(*Config)

	warnDeprecatedPerDetectorFlags(params.Logger, oCfg)

	oCfg = resolveDetection(params, oCfg, f.compiledDetectors,
		metadata.ProcessorResourceDetectionDetectHostIDByDefaultFeatureGate.IsEnabled())

	// The deprecated per-detector fail_on_missing_metadata fields are OR'd with this
	// top-level flag inside each affected detector, preserving per-detector scope.
	provider, err := f.getResourceProvider(params, oCfg.Retry, oCfg.Detectors, oCfg.DetectorConfig, oCfg.FailOnMissingMetadata)
	if err != nil {
		return nil, err
	}

	return &resourceDetectionProcessor{
		provider:           provider,
		override:           oCfg.Override,
		httpClientSettings: oCfg.ClientConfig,
		refreshInterval:    oCfg.RefreshInterval,
		telemetrySettings:  params.TelemetrySettings,
	}, nil
}

// resolveDetection returns the configuration the processor runs with.
//
// It returns cfg as is, unless detectHostIDByDefault is set and the processor is not configured.
// Then it returns a copy in which the detectors follow the host.id semantic conventions priority order.
func resolveDetection(params processor.Settings, cfg *Config, compiledDetectors []string, detectHostIDByDefault bool) *Config {
	if !detectHostIDByDefault {
		return cfg
	}
	if cfg.configuredByUser || !reflect.DeepEqual(cfg, createDefaultConfig()) {
		params.Logger.Debug("default host.id detection skipped because the processor is configured")
		return cfg
	}

	resolved := *cfg
	resolved.Detectors = nil
	// Do not overwrite incoming host.id (e.g. gateway Collector setup)
	resolved.Override = false
	add := func(detector string, resourceAttributes any) bool {
		if !slices.Contains(compiledDetectors, detector) {
			return false
		}
		resolved.Detectors = append(resolved.Detectors, detector)
		sdkbridge.SetEnabledAttributes(resourceAttributes, func(attribute string) bool {
			switch attribute {
			case string(conventions.HostIDKey), string(conventions.CloudProviderKey), string(conventions.CloudPlatformKey):
				return true
			}
			return false
		})
		return true
	}

	add(env.TypeStr, nil)
	// Skip other detectors if host.id is found by env
	if slices.Contains(compiledDetectors, env.TypeStr) && envProvidesHostID(params, cfg) {
		return &resolved
	}

	if add(eks.TypeStr, &resolved.DetectorConfig.EKSConfig.ResourceAttributes) {
		resolved.DetectorConfig.EKSConfig.NodeFromEnvVar = "K8S_NODE_NAME"
	}
	add(ec2.TypeStr, &resolved.DetectorConfig.EC2Config.ResourceAttributes)
	add(azure.TypeStr, &resolved.DetectorConfig.AzureConfig.ResourceAttributes)
	add(gcp.TypeStr, &resolved.DetectorConfig.GcpConfig.ResourceAttributes)
	add(k8sapi.TypeStr, &resolved.DetectorConfig.K8SAPIConfig.ResourceAttributes)
	// TODO: include the system detector after making it skip the container's machine ID.

	return &resolved
}

// envProvidesHostID reports whether the env detector detects host.id.
func envProvidesHostID(params processor.Settings, cfg *Config) bool {
	detector, err := env.NewDetector(params, cfg.DetectorConfig.EnvConfig, false)
	if err != nil {
		return false
	}
	// An error is reported by the env detector when the processor starts, so it is skipped there.
	res, _, err := detector.Detect(context.Background())
	if err != nil {
		return false
	}
	_, ok := res.Attributes().Get(string(conventions.HostIDKey))
	return ok
}

// warnDeprecatedPerDetectorFlags emits a deprecation warning if any per-detector
// fail_on_missing_metadata fields are set.
func warnDeprecatedPerDetectorFlags(logger *zap.Logger, oCfg *Config) {
	var affectedDetectors []string
	if oCfg.DetectorConfig.EC2Config.FailOnMissingMetadata { //nolint:staticcheck
		affectedDetectors = append(affectedDetectors, "ec2")
	}
	if oCfg.DetectorConfig.AlibabaECSConfig.FailOnMissingMetadata { //nolint:staticcheck
		affectedDetectors = append(affectedDetectors, "alibaba_ecs")
	}
	if oCfg.DetectorConfig.TencentCVMConfig.FailOnMissingMetadata { //nolint:staticcheck
		affectedDetectors = append(affectedDetectors, "tencent_cvm")
	}
	if oCfg.DetectorConfig.UpcloudConfig.FailOnMissingMetadata { //nolint:staticcheck
		affectedDetectors = append(affectedDetectors, "upcloud")
	}
	if oCfg.DetectorConfig.VultrConfig.FailOnMissingMetadata { //nolint:staticcheck
		affectedDetectors = append(affectedDetectors, "vultr")
	}
	if oCfg.DetectorConfig.OpenStackNovaConfig.FailOnMissingMetadata { //nolint:staticcheck
		affectedDetectors = append(affectedDetectors, "nova")
	}
	if len(affectedDetectors) > 0 {
		logger.Warn(
			"per-detector fail_on_missing_metadata fields are deprecated; use the top-level fail_on_missing_metadata instead",
			zap.Strings("affected_detectors", affectedDetectors),
		)
	}
}

func (f *factory) getResourceProvider(
	params processor.Settings,
	backoffConfig configretry.BackOffConfig,
	configuredDetectors []string,
	detectorConfigs DetectorConfig,
	failOnMissingMetadata bool,
) (*internal.ResourceProvider, error) {
	f.lock.Lock()
	defer f.lock.Unlock()

	if provider, ok := f.providers[params.ID]; ok {
		return provider, nil
	}

	detectorTypes := make([]internal.DetectorType, 0, len(configuredDetectors))
	configuredDetectorTypes := make([]string, 0, len(configuredDetectors))
	for _, key := range configuredDetectors {
		detectorType := strings.TrimSpace(key)
		detectorTypes = append(detectorTypes, internal.DetectorType(detectorType))
		configuredDetectorTypes = append(configuredDetectorTypes, detectorType)
	}

	params.Logger.Debug("resource detection processor detector configuration",
		zap.Strings("compiled_detectors", f.compiledDetectors),
		zap.Strings("configured_detectors", configuredDetectorTypes))

	provider, err := f.resourceProviderFactory.CreateResourceProvider(params, backoffConfig, failOnMissingMetadata, &detectorConfigs, detectorTypes...)
	if err != nil {
		return nil, err
	}

	f.providers[params.ID] = provider
	return provider, nil
}

func detectorFactories() map[internal.DetectorType]internal.DetectorFactory {
	return map[internal.DetectorType]internal.DetectorFactory{
		akamai.TypeStr:           akamai.NewDetector,
		alibabaecs.TypeStr:       alibabaecs.NewDetector,
		aks.TypeStr:              aks.NewDetector,
		azure.TypeStr:            azure.NewDetector,
		appservice.TypeStr:       appservice.NewDetector,
		containerapps.TypeStr:    containerapps.NewDetector,
		functions.TypeStr:        functions.NewDetector,
		consul.TypeStr:           consul.NewDetector,
		digitalocean.TypeStr:     digitalocean.NewDetector,
		docker.TypeStr:           docker.NewDetector,
		ec2.TypeStr:              ec2.NewDetector,
		ecs.TypeStr:              ecs.NewDetector,
		eks.TypeStr:              eks.NewDetector,
		elasticbeanstalk.TypeStr: elasticbeanstalk.NewDetector,
		lambda.TypeStr:           lambda.NewDetector,
		env.TypeStr:              env.NewDetector,
		gcp.TypeStr:              gcp.NewDetector,
		heroku.TypeStr:           heroku.NewDetector,
		hetzner.TypeStr:          hetzner.NewDetector,
		ibmcloudclassic.TypeStr:  ibmcloudclassic.NewDetector,
		ibmcloudvpc.TypeStr:      ibmcloudvpc.NewDetector,
		scaleway.TypeStr:         scaleway.NewDetector,
		system.TypeStr:           system.NewDetector,
		openshift.TypeStr:        openshift.NewDetector,
		nova.TypeStr:             nova.NewDetector,
		oraclecloud.TypeStr:      oraclecloud.NewDetector,
		k8sapi.TypeStr:           k8sapi.NewDetector,
		k8sapi.TypeStrAlias:      k8sapi.NewDeprecatedDetector,
		kubeadm.TypeStr:          kubeadm.NewDetector,
		dynatrace.TypeStr:        dynatrace.NewDetector,
		tencentcvm.TypeStr:       tencentcvm.NewDetector,
		upcloud.TypeStr:          upcloud.NewDetector,
		vultr.TypeStr:            vultr.NewDetector,
	}
}
