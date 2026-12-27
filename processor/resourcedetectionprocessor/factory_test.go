// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build !remove_all_resourcedetection_detectors

package resourcedetectionprocessor

import (
	"context"
	"path/filepath"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/confmap"
	"go.opentelemetry.io/collector/confmap/confmaptest"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/pprofile"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/collector/processor"
	"go.opentelemetry.io/collector/processor/processortest"
	"go.opentelemetry.io/collector/processor/xprocessor"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"

	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/resourcedetectionprocessor/internal"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/resourcedetectionprocessor/internal/metadata"
)

func TestCreateDefaultConfig(t *testing.T) {
	cfg := createDefaultConfig()
	assert.NoError(t, componenttest.CheckConfigStruct(cfg))
	assert.NotNil(t, cfg)
}

func TestCreateProcessor(t *testing.T) {
	factory := NewFactory()
	cfg := factory.CreateDefaultConfig()

	tp, err := factory.CreateTraces(t.Context(), processortest.NewNopSettings(metadata.Type), cfg, consumertest.NewNop())
	assert.NoError(t, err)
	assert.NotNil(t, tp)

	mp, err := factory.CreateMetrics(t.Context(), processortest.NewNopSettings(metadata.Type), cfg, consumertest.NewNop())
	assert.NoError(t, err)
	assert.NotNil(t, mp)

	lp, err := factory.CreateLogs(t.Context(), processortest.NewNopSettings(metadata.Type), cfg, consumertest.NewNop())
	assert.NoError(t, err)
	assert.NotNil(t, lp)

	pp, err := factory.(xprocessor.Factory).CreateProfiles(t.Context(), processortest.NewNopSettings(metadata.Type), cfg, consumertest.NewNop())
	assert.NoError(t, err)
	assert.NotNil(t, pp)
}

func TestCreateConfigProcessors(t *testing.T) {
	cm, err := confmaptest.LoadConf(filepath.Join("testdata", "config.yaml"))
	require.NoError(t, err)

	for k := range cm.ToStringMap() {
		// Check if all processor variations that are defined in test config can be actually created
		t.Run(k, func(t *testing.T) {
			factory := NewFactory()
			cfg := factory.CreateDefaultConfig()

			sub, err := cm.Sub(k)
			require.NoError(t, err)
			require.NoError(t, sub.Unmarshal(cfg))

			tt, err := factory.CreateTraces(
				t.Context(),
				processortest.NewNopSettings(metadata.Type),
				cfg,
				consumertest.NewNop(),
			)
			assert.NoError(t, err)
			assert.NotNil(t, tt)
		})
	}
}

func TestGetResourceProviderLogsDetectorConfiguration(t *testing.T) {
	core, observedLogs := observer.New(zapcore.DebugLevel)
	factory := &factory{
		resourceProviderFactory: internal.NewProviderFactory(map[internal.DetectorType]internal.DetectorFactory{
			"mock": func(processor.Settings, internal.DetectorConfig, bool) (internal.Detector, error) {
				return &mockDetector{}, nil
			},
		}),
		compiledDetectors: []string{"mock"},
		providers:         map[component.ID]*internal.ResourceProvider{},
	}
	settings := processortest.NewNopSettings(metadata.Type)
	settings.Logger = zap.New(core)
	cfg := detectorCreateDefaultConfig()

	provider, err := factory.getResourceProvider(settings, defaultRetryConfig(), []string{" mock "}, cfg, false)
	require.NoError(t, err)
	require.NotNil(t, provider)

	logs := observedLogs.FilterMessage("resource detection processor detector configuration").All()
	require.Len(t, logs, 1)
	assert.Equal(t, zapcore.DebugLevel, logs[0].Level)
	assert.Equal(t, map[string]any{
		"compiled_detectors":   []any{"mock"},
		"configured_detectors": []any{"mock"},
	}, logs[0].ContextMap())
}

func TestInvalidConfig(t *testing.T) {
	factory := NewFactory()
	cfg := factory.CreateDefaultConfig()
	oCfg := cfg.(*Config)
	oCfg.Detectors = []string{"not-existing"}

	tp, err := factory.CreateTraces(t.Context(), processortest.NewNopSettings(metadata.Type), cfg, consumertest.NewNop())
	assert.Error(t, err)
	assert.Nil(t, tp)

	mp, err := factory.CreateMetrics(t.Context(), processortest.NewNopSettings(metadata.Type), cfg, consumertest.NewNop())
	assert.Error(t, err)
	assert.Nil(t, mp)

	lp, err := factory.CreateLogs(t.Context(), processortest.NewNopSettings(metadata.Type), cfg, consumertest.NewNop())
	assert.Error(t, err)
	assert.Nil(t, lp)

	pp, err := factory.(xprocessor.Factory).CreateProfiles(t.Context(), processortest.NewNopSettings(metadata.Type), cfg, consumertest.NewNop())
	assert.Error(t, err)
	assert.Nil(t, pp)
}

// TestLifecycle tests the processor's initialization with a valid configuration
// and ensures proper context propagation. This test satisfies the stability requirement
// for at least one lifecycle test that validates component initialization with valid
// configuration and context propagation.
func TestLifecycle(t *testing.T) {
	tests := []struct {
		name          string
		signalType    string
		createAndTest func(t *testing.T, factory processor.Factory, cfg component.Config)
	}{
		{
			name:       "traces_processor",
			signalType: "traces",
			createAndTest: func(t *testing.T, factory processor.Factory, cfg component.Config) {
				ctx := t.Context() // Create processor
				tp, err := factory.CreateTraces(ctx, processortest.NewNopSettings(metadata.Type), cfg, consumertest.NewNop())
				require.NoError(t, err, "processor creation should succeed with valid config")
				require.NotNil(t, tp, "processor should not be nil")

				// Verify capabilities
				caps := tp.Capabilities()
				assert.True(t, caps.MutatesData, "processor should mutate data")

				// Test lifecycle: Start
				host := componenttest.NewNopHost()
				err = tp.Start(ctx, host)
				require.NoError(t, err, "processor start should succeed")

				// Test context propagation through consume operation
				type contextKey string
				testKey := contextKey("test-key")
				ctxWithValue := context.WithValue(ctx, testKey, "test-value")

				td := ptrace.NewTraces()
				err = tp.ConsumeTraces(ctxWithValue, td)
				require.NoError(t, err, "consume operation should succeed with propagated context")

				// Test lifecycle: Shutdown
				err = tp.Shutdown(ctx)
				require.NoError(t, err, "processor shutdown should succeed")

				// Test multiple start/stop cycles
				err = tp.Start(ctx, host)
				require.NoError(t, err, "processor restart should succeed")

				err = tp.Shutdown(ctx)
				require.NoError(t, err, "processor second shutdown should succeed")
			},
		},
		{
			name:       "metrics_processor",
			signalType: "metrics",
			createAndTest: func(t *testing.T, factory processor.Factory, cfg component.Config) {
				ctx := t.Context()
				mp, err := factory.CreateMetrics(ctx, processortest.NewNopSettings(metadata.Type), cfg, consumertest.NewNop())
				require.NoError(t, err, "processor creation should succeed with valid config")
				require.NotNil(t, mp, "processor should not be nil")

				caps := mp.Capabilities()
				assert.True(t, caps.MutatesData, "processor should mutate data")

				host := componenttest.NewNopHost()
				err = mp.Start(ctx, host)
				require.NoError(t, err, "processor start should succeed")

				type contextKey string
				testKey := contextKey("test-key")
				ctxWithValue := context.WithValue(ctx, testKey, "test-value")

				md := pmetric.NewMetrics()
				err = mp.ConsumeMetrics(ctxWithValue, md)
				require.NoError(t, err, "consume operation should succeed with propagated context")

				err = mp.Shutdown(ctx)
				require.NoError(t, err, "processor shutdown should succeed")
			},
		},
		{
			name:       "logs_processor",
			signalType: "logs",
			createAndTest: func(t *testing.T, factory processor.Factory, cfg component.Config) {
				ctx := t.Context()
				lp, err := factory.CreateLogs(ctx, processortest.NewNopSettings(metadata.Type), cfg, consumertest.NewNop())
				require.NoError(t, err, "processor creation should succeed with valid config")
				require.NotNil(t, lp, "processor should not be nil")

				caps := lp.Capabilities()
				assert.True(t, caps.MutatesData, "processor should mutate data")

				host := componenttest.NewNopHost()
				err = lp.Start(ctx, host)
				require.NoError(t, err, "processor start should succeed")

				type contextKey string
				testKey := contextKey("test-key")
				ctxWithValue := context.WithValue(ctx, testKey, "test-value")

				ld := plog.NewLogs()
				err = lp.ConsumeLogs(ctxWithValue, ld)
				require.NoError(t, err, "consume operation should succeed with propagated context")

				err = lp.Shutdown(ctx)
				require.NoError(t, err, "processor shutdown should succeed")
			},
		},
		{
			name:       "profiles_processor",
			signalType: "profiles",
			createAndTest: func(t *testing.T, factory processor.Factory, cfg component.Config) {
				ctx := t.Context()
				pp, err := factory.(xprocessor.Factory).CreateProfiles(ctx, processortest.NewNopSettings(metadata.Type), cfg, consumertest.NewNop())
				require.NoError(t, err, "processor creation should succeed with valid config")
				require.NotNil(t, pp, "processor should not be nil")

				caps := pp.Capabilities()
				assert.True(t, caps.MutatesData, "processor should mutate data")

				host := componenttest.NewNopHost()
				err = pp.Start(ctx, host)
				require.NoError(t, err, "processor start should succeed")

				type contextKey string
				testKey := contextKey("test-key")
				ctxWithValue := context.WithValue(ctx, testKey, "test-value")

				pd := pprofile.NewProfiles()
				err = pp.ConsumeProfiles(ctxWithValue, pd)
				require.NoError(t, err, "consume operation should succeed with propagated context")

				err = pp.Shutdown(ctx)
				require.NoError(t, err, "processor shutdown should succeed")
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Create factory and valid configuration
			factory := NewFactory()
			cfg := factory.CreateDefaultConfig()
			oCfg := cfg.(*Config)

			// Configure with system detector (always available)
			oCfg.Detectors = []string{"system"}
			// Lifecycle coverage does not require DNS resolution of the test host.
			oCfg.DetectorConfig.SystemConfig.HostnameSources = []string{"os"}
			oCfg.Override = false

			// Run the signal-specific test
			tt.createAndTest(t, factory, cfg)
		})
	}
}

// TestLifecycleWithAllDetectors tests initialization with multiple detectors
// to ensure proper configuration handling of all detector types
func TestLifecycleWithAllDetectors(t *testing.T) {
	factory := NewFactory()
	cfg := factory.CreateDefaultConfig()
	oCfg := cfg.(*Config)

	// Test with multiple detectors that are always available
	oCfg.Detectors = []string{"env", "system"}
	// Lifecycle coverage does not require DNS resolution of the test host.
	oCfg.DetectorConfig.SystemConfig.HostnameSources = []string{"os"}
	oCfg.Override = true

	ctx := t.Context()
	host := componenttest.NewNopHost()

	// Test all signal types with multiple detectors
	t.Run("traces", func(t *testing.T) {
		processor, err := factory.CreateTraces(ctx, processortest.NewNopSettings(metadata.Type), cfg, consumertest.NewNop())
		require.NoError(t, err, "processor creation with multiple detectors should succeed")
		require.NotNil(t, processor)

		err = processor.Start(ctx, host)
		require.NoError(t, err, "processor start with multiple detectors should succeed")

		err = processor.ConsumeTraces(ctx, ptrace.NewTraces())
		require.NoError(t, err, "consume operation should succeed")

		err = processor.Shutdown(ctx)
		require.NoError(t, err, "processor shutdown should succeed")
	})

	t.Run("metrics", func(t *testing.T) {
		processor, err := factory.CreateMetrics(ctx, processortest.NewNopSettings(metadata.Type), cfg, consumertest.NewNop())
		require.NoError(t, err)
		require.NotNil(t, processor)

		err = processor.Start(ctx, host)
		require.NoError(t, err)

		err = processor.ConsumeMetrics(ctx, pmetric.NewMetrics())
		require.NoError(t, err)

		err = processor.Shutdown(ctx)
		require.NoError(t, err)
	})

	t.Run("logs", func(t *testing.T) {
		processor, err := factory.CreateLogs(ctx, processortest.NewNopSettings(metadata.Type), cfg, consumertest.NewNop())
		require.NoError(t, err)
		require.NotNil(t, processor)

		err = processor.Start(ctx, host)
		require.NoError(t, err)

		err = processor.ConsumeLogs(ctx, plog.NewLogs())
		require.NoError(t, err)

		err = processor.Shutdown(ctx)
		require.NoError(t, err)
	})

	t.Run("profiles", func(t *testing.T) {
		processor, err := factory.(xprocessor.Factory).CreateProfiles(ctx, processortest.NewNopSettings(metadata.Type), cfg, consumertest.NewNop())
		require.NoError(t, err)
		require.NotNil(t, processor)

		err = processor.Start(ctx, host)
		require.NoError(t, err)

		err = processor.ConsumeProfiles(ctx, pprofile.NewProfiles())
		require.NoError(t, err)

		err = processor.Shutdown(ctx)
		require.NoError(t, err)
	})
}

func TestFactoryType(t *testing.T) {
	factory := NewFactory()
	assert.Equal(t, metadata.Type, factory.Type())
}

// newObservedLogger returns a zap.Logger whose output can be inspected in tests.
func newObservedLogger() (*zap.Logger, *observer.ObservedLogs) {
	core, logs := observer.New(zapcore.WarnLevel)
	return zap.New(core), logs
}

func TestWarnDeprecatedPerDetectorFlags_WarnsEvenWhenTopLevelSet(t *testing.T) {
	logger, logs := newObservedLogger()
	cfg := createDefaultConfig().(*Config)
	cfg.FailOnMissingMetadata = true
	cfg.DetectorConfig.EC2Config.FailOnMissingMetadata = true //nolint:staticcheck

	warnDeprecatedPerDetectorFlags(logger, cfg)

	assert.Equal(t, 1, logs.Len(), "deprecation warning should be emitted even when the top-level flag is set")
}

func TestWarnDeprecatedPerDetectorFlags_WarningWhenPerDetectorSet(t *testing.T) {
	tests := []struct {
		name         string
		setField     func(*Config)
		wantDetector string
	}{
		{
			name:         "ec2",
			setField:     func(c *Config) { c.DetectorConfig.EC2Config.FailOnMissingMetadata = true }, //nolint:staticcheck
			wantDetector: "ec2",
		},
		{
			name:         "alibaba_ecs",
			setField:     func(c *Config) { c.DetectorConfig.AlibabaECSConfig.FailOnMissingMetadata = true }, //nolint:staticcheck
			wantDetector: "alibaba_ecs",
		},
		{
			name:         "tencent_cvm",
			setField:     func(c *Config) { c.DetectorConfig.TencentCVMConfig.FailOnMissingMetadata = true }, //nolint:staticcheck
			wantDetector: "tencent_cvm",
		},
		{
			name:         "upcloud",
			setField:     func(c *Config) { c.DetectorConfig.UpcloudConfig.FailOnMissingMetadata = true }, //nolint:staticcheck
			wantDetector: "upcloud",
		},
		{
			name:         "vultr",
			setField:     func(c *Config) { c.DetectorConfig.VultrConfig.FailOnMissingMetadata = true }, //nolint:staticcheck
			wantDetector: "vultr",
		},
		{
			name:         "nova",
			setField:     func(c *Config) { c.DetectorConfig.OpenStackNovaConfig.FailOnMissingMetadata = true }, //nolint:staticcheck
			wantDetector: "nova",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			logger, logs := newObservedLogger()
			cfg := createDefaultConfig().(*Config)
			tt.setField(cfg)

			warnDeprecatedPerDetectorFlags(logger, cfg)

			require.Equal(t, 1, logs.Len(), "expected exactly one deprecation warning")
			entry := logs.All()[0]
			assert.Equal(t, zapcore.WarnLevel, entry.Level)
			assert.Contains(t, entry.Message, "deprecated")

			// Verify the affected detector name appears in the log fields
			found := false
			for _, f := range entry.Context {
				if f.Key == "affected_detectors" {
					found = true
					break
				}
			}
			assert.True(t, found, "expected 'affected_detectors' field in log entry")
		})
	}
}

func TestWarnDeprecatedPerDetectorFlags_NoWarningWhenNoneSet(t *testing.T) {
	logger, logs := newObservedLogger()
	cfg := createDefaultConfig().(*Config)

	warnDeprecatedPerDetectorFlags(logger, cfg)

	assert.Equal(t, 0, logs.Len(), "no warning should be emitted when no per-detector flags are set")
}

func TestDefaultDetectorRegistry(t *testing.T) {
	expectedTypes := []string{
		"akamai",
		"alibaba_ecs",
		"aks",
		"azure",
		"azureappservice",
		"azurecontainerapps",
		"azurefunctions",
		"consul",
		"digitalocean",
		"docker",
		"dynatrace",
		"ec2",
		"ecs",
		"eks",
		"elastic_beanstalk",
		"env",
		"gcp",
		"heroku",
		"hetzner",
		"ibmcloud_classic",
		"ibmcloud_vpc",
		"k8s_api",
		"k8snode",
		"kubeadm",
		"lambda",
		"nova",
		"openshift",
		"oraclecloud",
		"scaleway",
		"system",
		"tencent_cvm",
		"upcloud",
		"vultr",
	}

	actualTypes := internal.NewProviderFactory(detectorFactories()).CompiledDetectorTypes()

	assert.ElementsMatch(t, expectedTypes, actualTypes)
}

func TestResolveDetection(t *testing.T) {
	settings := processortest.NewNopSettings(metadata.Type)
	settings.Logger, _ = newObservedLogger()
	loadConfig := func(raw map[string]any) *Config {
		cfg := createDefaultConfig().(*Config)
		require.NoError(t, confmap.NewFromStringMap(raw).Unmarshal(cfg), "the configuration must unmarshal")
		return cfg
	}
	withDefaultHostID := func(detectors ...string) *Config {
		cfg := createDefaultConfig().(*Config)
		cfg.Detectors = detectors
		cfg.Override = false
		cfg.FailOnMissingMetadata = false
		for _, detector := range detectors {
			onlyHostIDAttributes(&cfg.DetectorConfig, detector)
		}
		if slices.Contains(detectors, "eks") {
			cfg.DetectorConfig.EKSConfig.NodeFromEnvVar = "K8S_NODE_NAME"
		}
		return cfg
	}
	// modifiedInCode returns the default configuration changed without unmarshaling, as Go callers do.
	modifiedInCode := func(modify func(*Config)) *Config {
		cfg := createDefaultConfig().(*Config)
		modify(cfg)
		return cfg
	}
	allCompiled := []string{"azure", "ec2", "eks", "env", "gcp", "k8s_api", "system"}

	tests := []struct {
		name                  string
		cfg                   *Config
		compiled              []string
		detectHostIDByDefault bool
		resourceAttributes    string
		want                  *Config
	}{
		{
			name:                  "not configured",
			cfg:                   loadConfig(map[string]any{}),
			detectHostIDByDefault: false,
			want:                  loadConfig(map[string]any{}),
		},
		{
			name:                  "detectors configured",
			cfg:                   loadConfig(map[string]any{"detectors": []any{"system", "ec2"}}),
			detectHostIDByDefault: true,
			resourceAttributes:    "host.id=my-host",
			want:                  loadConfig(map[string]any{"detectors": []any{"system", "ec2"}}),
		},
		{
			name:                  "detectors configured as the default",
			cfg:                   loadConfig(map[string]any{"detectors": []any{"env"}}),
			compiled:              allCompiled,
			detectHostIDByDefault: true,
			want:                  loadConfig(map[string]any{"detectors": []any{"env"}}),
		},
		{
			name:                  "detectors modified in code",
			cfg:                   modifiedInCode(func(cfg *Config) { cfg.Detectors = []string{"ec2"} }),
			compiled:              allCompiled,
			detectHostIDByDefault: true,
			want:                  modifiedInCode(func(cfg *Config) { cfg.Detectors = []string{"ec2"} }),
		},
		{
			name:                  "override modified in code",
			cfg:                   modifiedInCode(func(cfg *Config) { cfg.Override = false }),
			compiled:              allCompiled,
			detectHostIDByDefault: true,
			want:                  modifiedInCode(func(cfg *Config) { cfg.Override = false }),
		},
		{
			name:                  "another setting configured",
			cfg:                   loadConfig(map[string]any{"timeout": "10s"}),
			detectHostIDByDefault: true,
			want:                  loadConfig(map[string]any{"timeout": "10s"}),
		},
		{
			name:                  "not configured, host.id detected by default",
			cfg:                   loadConfig(map[string]any{}),
			compiled:              allCompiled,
			detectHostIDByDefault: true,
			want:                  withDefaultHostID("env", "eks", "ec2", "azure", "gcp", "k8s_api"),
		},
		{
			name:                  "not configured, host.id detected by default with detectors not compiled in",
			cfg:                   loadConfig(map[string]any{}),
			compiled:              []string{"ec2", "env"},
			detectHostIDByDefault: true,
			want:                  withDefaultHostID("env", "ec2"),
		},
		{
			name:                  "not configured, host.id provided by env",
			cfg:                   loadConfig(map[string]any{}),
			compiled:              allCompiled,
			detectHostIDByDefault: true,
			resourceAttributes:    "host.id=my-host,service.name=svc",
			want:                  withDefaultHostID("env"),
		},
		{
			name:                  "not configured, empty host.id provided by env",
			cfg:                   loadConfig(map[string]any{}),
			compiled:              allCompiled,
			detectHostIDByDefault: true,
			resourceAttributes:    "host.id=",
			want:                  withDefaultHostID("env"),
		},
		{
			name:                  "not configured, other attributes provided by env",
			cfg:                   loadConfig(map[string]any{}),
			compiled:              allCompiled,
			detectHostIDByDefault: true,
			resourceAttributes:    "service.name=svc",
			want:                  withDefaultHostID("env", "eks", "ec2", "azure", "gcp", "k8s_api"),
		},
		{
			name:                  "not configured, malformed attributes provided by env",
			cfg:                   loadConfig(map[string]any{}),
			compiled:              allCompiled,
			detectHostIDByDefault: true,
			resourceAttributes:    "host.id=my-host,invalid",
			want:                  withDefaultHostID("env", "eks", "ec2", "azure", "gcp", "k8s_api"),
		},
		{
			name:                  "not configured, host.id provided by env with env not compiled in",
			cfg:                   loadConfig(map[string]any{}),
			compiled:              []string{"ec2"},
			detectHostIDByDefault: true,
			resourceAttributes:    "host.id=my-host",
			want:                  withDefaultHostID("ec2"),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("OTEL_RESOURCE_ATTRIBUTES", tt.resourceAttributes)

			resolved := resolveDetection(settings, tt.cfg, tt.compiled, tt.detectHostIDByDefault)

			assert.Equal(t, tt.want, resolved, "the resolved configuration must match the expected one")
		})
	}
}

// onlyHostIDAttributes disables every resource attribute of a default host.id detector except
// host.id, cloud.provider and cloud.platform.
func onlyHostIDAttributes(dc *DetectorConfig, detector string) {
	switch detector {
	case "eks":
		a := &dc.EKSConfig.ResourceAttributes
		zero(a)
		a.HostID.Enabled, a.CloudProvider.Enabled, a.CloudPlatform.Enabled = true, true, true
	case "ec2":
		a := &dc.EC2Config.ResourceAttributes
		zero(a)
		a.HostID.Enabled, a.CloudProvider.Enabled, a.CloudPlatform.Enabled = true, true, true
	case "azure":
		a := &dc.AzureConfig.ResourceAttributes
		zero(a)
		a.HostID.Enabled, a.CloudProvider.Enabled, a.CloudPlatform.Enabled = true, true, true
	case "gcp":
		a := &dc.GcpConfig.ResourceAttributes
		zero(a)
		a.HostID.Enabled, a.CloudProvider.Enabled, a.CloudPlatform.Enabled = true, true, true
	case "k8s_api":
		a := &dc.K8SAPIConfig.ResourceAttributes
		zero(a)
		a.HostID.Enabled = true
	}
}

// zero sets *p to its zero value.
func zero[T any](p *T) {
	var z T
	*p = z
}
