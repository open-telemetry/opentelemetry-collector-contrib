// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build !freebsd && !solaris

package datadogextension // import "github.com/open-telemetry/opentelemetry-collector-contrib/extension/datadogextension"

import (
	"context"
	"runtime"
	"slices"
	"sync"
	"time"

	coreconfig "github.com/DataDog/datadog-agent/comp/core/config"
	ddMetrics "github.com/DataDog/datadog-agent/pkg/metrics"
	"github.com/DataDog/datadog-agent/pkg/opentelemetry-mapping-go/otlp/attributes/source"
	"github.com/google/uuid"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componentstatus"
	"go.opentelemetry.io/collector/confmap"
	"go.opentelemetry.io/collector/extension"
	"go.opentelemetry.io/collector/extension/extensioncapabilities"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/service"
	"go.opentelemetry.io/collector/service/hostcapabilities"
	conventions "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/extension/datadogextension/internal/componentchecker"
	"github.com/open-telemetry/opentelemetry-collector-contrib/extension/datadogextension/internal/httpserver"
	"github.com/open-telemetry/opentelemetry-collector-contrib/extension/datadogextension/internal/metrics"
	"github.com/open-telemetry/opentelemetry-collector-contrib/extension/datadogextension/internal/payload"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/datadog/hostmetadata/detectors"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/datadog/agentcomponents"
	datadogconfig "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/datadog/config"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/datadog/productproxy"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/datadog/remoteconfig"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/datadog/sdk"
)

const (
	payloadSendingInterval = 5 * time.Minute
	payloadTTL             = payloadSendingInterval * 3
)

// uuidProvider defines an interface for generating UUIDs, allowing for mocking in tests.
type uuidProvider interface {
	NewString() string
}

// realUUIDProvider is the concrete implementation of uuidProvider that uses the google/uuid package.
type realUUIDProvider struct{}

// NewString returns a new UUID string using the real uuid package.
func (*realUUIDProvider) NewString() string {
	return uuid.New().String()
}

type configs struct {
	collector *confmap.Conf
	extension *Config
	mutex     sync.RWMutex
}

type info struct {
	host               source.Source
	hostnameSource     string
	uuid               string
	build              component.BuildInfo
	modules            service.ModuleInfos
	resourceAttributes map[string]string
}

type payloadSender struct {
	ticker  *time.Ticker
	ctx     context.Context
	cancel  context.CancelFunc
	channel chan struct{}
	once    sync.Once
}

type datadogExtension struct {
	sdkListener         extension.Extension
	sdkStarted          bool
	extension.Extension // Embed base Extension for common functionality.

	// struct to store extension and collector configs
	configs *configs

	// components to assist in payload sending/logging
	logger            *zap.Logger
	serializer        agentcomponents.SerializerWithForwarder
	telemetrySettings component.TelemetrySettings

	// struct to store extension info
	info *info

	// host stores the component host for use when creating the HTTP server
	host component.Host

	otelCollectorMetadata *payload.OtelCollector
	httpServer            *httpserver.Server

	// Fields for periodic payload sending
	payloadSender *payloadSender
}

var (
	_ extensioncapabilities.ConfigSnapshotWatcher  = (*datadogExtension)(nil)
	_ extensioncapabilities.PipelineWatcher        = (*datadogExtension)(nil)
	_ extensioncapabilities.ComponentStatusWatcher = (*datadogExtension)(nil)
)

// NotifyConfigSnapshot implements the extensioncapabilities.ConfigSnapshotWatcher interface, which allows
// this extension to be notified of the Collector's effective configuration.
// This method is called during startup by the Collector's service after calling Start.
func (e *datadogExtension) NotifyConfigSnapshot(_ context.Context, configSnapshot extensioncapabilities.ConfigSnapshot) error {
	e.configs.mutex.Lock()
	defer e.configs.mutex.Unlock()

	conf := configSnapshot.Effective()
	if conf == nil {
		conf = confmap.New()
	}

	e.configs.collector = conf

	// Create the build info struct for the payload
	buildInfo := payload.CustomBuildInfo{
		Command:     e.info.build.Command,
		Description: e.info.build.Description,
		Version:     e.info.build.Version,
	}

	// Get the full collector configuration as a flattened JSON string
	fullConfig := componentchecker.DataToFlattenedJSONString(e.configs.collector.ToStringMap())

	// Prepare the base payload
	otelCollectorPayload := payload.PrepareOtelCollectorMetadata(
		e.info.host.SourceIdentifier.Primary,
		e.info.hostnameSource,
		e.info.uuid,
		e.info.build.Version, // This is the same version from buildInfo; it is possible we could want to set a different version here in the future
		e.configs.extension.API.Site,
		fullConfig,
		e.configs.extension.DeploymentType,
		e.configs.extension.InstallationMethod,
		buildInfo,
		int64(payloadTTL),
		e.configs.extension.GatewayService,
		e.configs.extension.GatewayDestination,
	)

	// Populate resource attributes collected from TelemetrySettings.Resource
	otelCollectorPayload.CollectorResourceAttributes = e.info.resourceAttributes

	// Populate the full list of components available in the collector build
	moduleInfoJSON, err := componentchecker.PopulateFullComponentsJSON(e.info.modules, e.configs.collector)
	if err != nil {
		e.logger.Warn("Failed to populate full components list", zap.Error(err))
	} else {
		otelCollectorPayload.FullComponents = moduleInfoJSON.GetFullComponentsList()
	}

	// Populate the list of components that are active in a pipeline
	activeComponents, err := componentchecker.PopulateActiveComponents(e.logger, e.configs.collector, moduleInfoJSON)
	if err != nil {
		e.logger.Warn("Failed to populate active components list", zap.Error(err))
	} else if activeComponents != nil {
		otelCollectorPayload.ActiveComponents = *activeComponents
	}

	// TODO: Populate HealthStatus from the pkg/status.
	// https://datadoghq.atlassian.net/browse/OTEL-2663
	// For now, we leave it as an empty string.
	otelCollectorPayload.HealthStatus = "{}"

	// Store the created payload in the extension struct
	e.otelCollectorMetadata = &otelCollectorPayload
	e.logger.Debug("Datadog extension payload created", zap.Any("payload", e.otelCollectorMetadata))

	// Create and start the HTTP server
	e.httpServer = httpserver.NewServer(
		e.logger,
		e.serializer,
		e.configs.extension.HTTPConfig,
		e.info.host.SourceIdentifier.Primary,
		e.info.uuid,
		otelCollectorPayload,
		e.telemetrySettings,
	)
	startErr := e.httpServer.Start(context.Background(), e.host)
	if startErr != nil {
		return startErr
	}
	_, err = e.httpServer.SendPayload()
	if err != nil {
		return err
	}

	// Start periodic payload sending (every 30 minutes)
	e.startPeriodicPayloadSending()

	return nil
}

// Ready implements the extensioncapabilities.PipelineWatcher interface.
func (*datadogExtension) Ready() error {
	return nil
}

// NotReady implements the extensioncapabilities.PipelineWatcher interface.
func (*datadogExtension) NotReady() error {
	return nil
}

// Changed implements the extensioncapabilities.ComponentStatusWatcher interface.
func (*datadogExtension) Changed(
	*componentstatus.InstanceID,
	*componentstatus.Event,
) {
}

// Start starts the extension via the component interface.
func (e *datadogExtension) Start(ctx context.Context, host component.Host) error {
	// Store host for later use when creating the HTTP server
	e.host = host

	// Retrieve module information from the host
	if mi, ok := host.(hostcapabilities.ModuleInfo); ok {
		e.info.modules = mi.GetModuleInfos()
	} else {
		e.logger.Warn("Host does not implement hostcapabilities.ModuleInfo, component list in payload will be empty.")
	}

	// Start the serializer if it's available
	if e.serializer != nil {
		if err := e.serializer.Start(); err != nil {
			return err
		}
	}
	if e.sdkListener != nil {
		if err := e.sdkListener.Start(ctx, host); err != nil {
			if e.serializer != nil {
				e.serializer.Stop()
			}
			return err
		}
		e.sdkStarted = true
	}
	return nil
}

// Shutdown stops the extension via the component interface.
// It shuts down the HTTP server, stops forwarder, and passes signal on
// channel to end goroutine that sends the Datadog otel_collector payloads.
func (e *datadogExtension) Shutdown(ctx context.Context) error {
	ctxWithTimeout, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	var sdkErr error
	if e.sdkStarted {
		sdkErr = e.sdkListener.Shutdown(ctxWithTimeout)
		e.sdkStarted = false
	}
	// Stop periodic payload sending
	e.stopPeriodicPayloadSending()

	if e.httpServer != nil {
		e.httpServer.Stop(ctxWithTimeout)
	}
	// Stop the serializer if it's available
	if e.serializer != nil {
		e.serializer.Stop()
	}
	return sdkErr
}

// sendLivenessMetric sends the otel.datadog_extension.running metric to indicate the extension is active
func (e *datadogExtension) sendLivenessMetric(_ context.Context) error {
	now := pcommon.NewTimestampFromTime(time.Now())
	timestamp := uint64(now)
	buildTags := metrics.TagsFromBuildInfo(e.info.build)

	// Add hostname source tag to indicate whether hostname was configured or inferred
	allTags := append([]string{}, buildTags...)
	allTags = append(allTags, "hostname_source:"+e.info.hostnameSource)

	// Create the liveness metric serie directly in agent format
	serie := metrics.CreateLivenessSerie(e.info.host.SourceIdentifier.Primary, timestamp, allTags)

	// Send using the serializer (forwarder handles retries internally)
	err := e.serializer.SendSeriesWithMetadata(ddMetrics.Series{serie})
	if err != nil {
		e.logger.Error("Failed to send extension liveness metric", zap.Error(err))
		return err
	}

	e.logger.Debug("Successfully sent extension liveness metric",
		zap.String("hostname", e.info.host.SourceIdentifier.Primary),
		zap.String("hostname_source", e.info.hostnameSource))
	return nil
}

// startPeriodicPayloadSending starts a goroutine that sends payloads on payloadSendingInterval
func (e *datadogExtension) startPeriodicPayloadSending() {
	e.payloadSender.once.Do(func() {
		go func() {
			defer e.payloadSender.ticker.Stop()

			// Send initial liveness metric on startup
			if err := e.sendLivenessMetric(e.payloadSender.ctx); err != nil {
				e.logger.Warn("Failed to send initial liveness metric", zap.Error(err))
			}

			for {
				select {
				case <-e.payloadSender.ticker.C:
					e.logger.Debug("Sending periodic payloads to Datadog")

					// Send liveness metric first
					if err := e.sendLivenessMetric(e.payloadSender.ctx); err != nil {
						e.logger.Error("Failed to send periodic liveness metric", zap.Error(err))
					}

					// Wait 1 minute before sending metadata payload
					e.logger.Debug("Waiting 1 minute before sending metadata payload")
					select {
					case <-time.After(1 * time.Minute):
						// Send metadata payload after delay
						if _, err := e.httpServer.SendPayload(); err != nil {
							e.logger.Error("Failed to send periodic payload", zap.Error(err))
						} else {
							e.logger.Debug("Successfully sent periodic payload to Datadog")
						}
					case <-e.payloadSender.ctx.Done():
						e.logger.Debug("Stopping periodic payload sending during delay")
						return
					}

				case <-e.payloadSender.ctx.Done():
					e.logger.Debug("Stopping periodic payload sending")
					return
				case <-e.payloadSender.channel:
					// Allow manual triggering of payload sending if needed
					// Manual triggers should send immediately without delay
					e.logger.Debug("Manually triggered payload send")

					// Send liveness metric first
					if err := e.sendLivenessMetric(e.payloadSender.ctx); err != nil {
						e.logger.Error("Failed to send manually triggered liveness metric", zap.Error(err))
					}

					// Send metadata payload immediately on manual trigger
					if _, err := e.httpServer.SendPayload(); err != nil {
						e.logger.Error("Failed to send manually triggered payload", zap.Error(err))
					}
				}
			}
		}()

		e.logger.Info("Started periodic payload sending", zap.Duration("interval", payloadSendingInterval))
	})
}

// stopPeriodicPayloadSending stops the periodic payload sending goroutine
func (e *datadogExtension) stopPeriodicPayloadSending() {
	if e.payloadSender == nil {
		return
	}
	if e.payloadSender.cancel != nil {
		e.payloadSender.cancel()
	}
	if e.payloadSender.ticker != nil {
		e.payloadSender.ticker.Stop()
	}
	if e.payloadSender.channel != nil {
		close(e.payloadSender.channel)
	}
}

// GetSerializer returns the configured serializer with proxy settings from ClientConfig.
// This allows other components (like exporters) to use the same serializer instance
// with the same proxy configuration.
func (e *datadogExtension) GetSerializer() agentcomponents.SerializerWithForwarder {
	return e.serializer
}

// buildAgentConfig builds the Agent config component backing this extension's serializer
// and forwarder. Extracted so option propagation can be unit tested on its own.
//
// extraOptions are host-supplied (see WithConfigOptions) and applied last, so they can
// override anything set below.
func buildAgentConfig(cfg *Config, extraOptions ...agentcomponents.ConfigOption) coreconfig.Component {
	ddConfig := &datadogconfig.Config{
		API:          cfg.API,
		ClientConfig: cfg.ClientConfig,
	}
	options := []agentcomponents.ConfigOption{
		agentcomponents.WithAPIConfig(ddConfig),
		agentcomponents.WithForwarderConfig(),
		agentcomponents.WithPayloadsConfig(),
		// Use ClientConfig proxy and TLS settings instead of environment variables
		agentcomponents.WithProxy(ddConfig),
		agentcomponents.WithTLSSetting(ddConfig),
		// logging_frequency required to be set to avoid "divide by zero" error
		agentcomponents.WithLoggingConfig(),
	}
	return agentcomponents.NewConfigComponent(append(options, extraOptions...)...)
}

const (
	rcExperimentalWarning       = "SDK Remote Configuration is experimental and may be replaced by an OpAMP-based mechanism; configuration and on-disk cache format may change or be removed without notice"
	productsExperimentalWarning = "SDK product forwarding is experimental and may be replaced or removed; configuration may change or be removed without notice"
)

func newExtension(
	ctx context.Context,
	cfg *Config,
	set extension.Settings,
	hostProvider source.Provider,
	uuidProvider uuidProvider,
	configOptions ...agentcomponents.ConfigOption,
) (*datadogExtension, error) {
	var host source.Source
	var hostnameSource string
	if cfg.Hostname != "" && configDetectorFirst(cfg.HostnameDetection.Detectors) {
		// Hostname is already known from config and the config detector has the highest priority;
		// skip the source provider to avoid unnecessary cloud metadata probes
		// (e.g. GCP metadata server on non-GCP hosts).
		hostnameSource = "config"
		host = source.Source{Kind: source.HostnameKind, Identifier: cfg.Hostname, SourceIdentifier: source.SourceIdentifier{Primary: cfg.Hostname}} //nolint:staticcheck // SA1019: dual-write during Source.Identifier migration (datadog-agent#51116)
	} else {
		var err error
		host, err = hostProvider.Source(context.Background())
		if err != nil {
			return nil, err
		}
		hostnameSource = "inferred"
		if cfg.Hostname != "" && host.SourceIdentifier.Primary == cfg.Hostname && hasConfigDetector(cfg.HostnameDetection.Detectors) {
			// A higher priority detector was unavailable, so the hostname comes from the config detector.
			hostnameSource = "config"
		}
	}

	// Create agent components
	configComponent := buildAgentConfig(cfg, configOptions...)
	var sdkListener extension.Extension
	if cfg.sdkEnabled() {
		var routes []sdk.Route
		if cfg.RemoteConfig != nil && cfg.RemoteConfig.Enabled {
			rc, err := remoteconfig.New(set, cfg.rcConfig(), configComponent, host.SourceIdentifier.Primary)
			if err != nil {
				return nil, err
			}
			set.Logger.Warn(rcExperimentalWarning)
			if ignored := cfg.rcIgnoredClientSettings(); len(ignored) > 0 {
				set.Logger.Warn("Remote Configuration does not apply these HTTP client settings to its backend connection; it uses only the proxy settings", zap.Strings("settings", ignored))
			}
			routes = append(routes, rc.Route())
		}
		if cfg.Products.Enabled() {
			set.Logger.Warn(productsExperimentalWarning)
		}
		routes = append(routes, productproxy.Routes(cfg.Products, productproxy.Settings{
			APIKey: cfg.API.Key, Site: cfg.API.Site, Hostname: host.SourceIdentifier.Primary,
			Client: cfg.ClientConfig, Extension: set, MaxRequestBodySize: cfg.sdkConfig().ServerConfig.MaxRequestBodySize,
		})...)
		var err error
		sdkListener, err = sdk.New(set, cfg.sdkConfig(), routes...)
		if err != nil {
			return nil, err
		}
	}
	logComponent := agentcomponents.NewLogComponent(set.TelemetrySettings)
	serializer := agentcomponents.NewSerializerComponent(configComponent, logComponent, host.SourceIdentifier.Primary)

	// Collect resource attributes from TelemetrySettings.Resource
	// Format: map[string]string
	resourceMap := make(map[string]string)
	if attrs := set.Resource.Attributes(); attrs.Len() > 0 {
		attrs.Range(func(k string, v pcommon.Value) bool {
			resourceMap[k] = v.AsString()
			return true
		})
	}
	// Ensure os.type is always present; defer to any value already set by a resource detector
	if _, ok := resourceMap[string(conventions.OSTypeKey)]; !ok {
		resourceMap[string(conventions.OSTypeKey)] = runtime.GOOS
	}

	// configure payloadSender struct
	ctxWithCancel, cancel := context.WithCancel(ctx)
	ticker := time.NewTicker(payloadSendingInterval)
	channel := make(chan struct{}, 1)

	e := &datadogExtension{
		sdkListener:       sdkListener,
		configs:           &configs{extension: cfg},
		logger:            set.Logger,
		serializer:        serializer,
		telemetrySettings: set.TelemetrySettings,
		info: &info{
			host:               host,
			hostnameSource:     hostnameSource,
			uuid:               uuidProvider.NewString(),
			build:              set.BuildInfo,
			modules:            service.ModuleInfos{}, // moduleInfos will be populated in Start()
			resourceAttributes: resourceMap,
		},
		payloadSender: &payloadSender{
			ctx:     ctxWithCancel,
			cancel:  cancel,
			ticker:  ticker,
			channel: channel,
		},
	}
	return e, nil
}

// configDetectorFirst returns true if the config hostname detector has the highest priority.
// A nil list means the default detectors, where config comes first.
func configDetectorFirst(names []string) bool {
	if names == nil {
		return true
	}
	return len(names) > 0 && names[0] == detectors.Config
}

// hasConfigDetector returns true if the config hostname detector is used.
// A nil list means the default detectors, which include config.
func hasConfigDetector(names []string) bool {
	return names == nil || slices.Contains(names, detectors.Config)
}
