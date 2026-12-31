// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package lookupprocessor

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/confmap"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/featuregate"
	"go.opentelemetry.io/collector/processor"
	"go.opentelemetry.io/collector/processor/processortest"

	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/lookupprocessor/internal/metadata"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/lookupprocessor/lookupsource"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/lookupprocessor/source/csv"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/lookupprocessor/source/dns"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/lookupprocessor/source/noop"
)

func testLookupConfig(key string) LookupConfig {
	return LookupConfig{
		Key:        key,
		Attributes: []AttributeMapping{{Destination: "test.result"}},
	}
}

func TestNewFactory(t *testing.T) {
	factory := NewFactory()

	assert.Equal(t, metadata.Type, factory.Type())

	cfg := factory.CreateDefaultConfig()
	require.NotNil(t, cfg)
	require.IsType(t, &Config{}, cfg)

	// Default source type should be noop
	assert.Equal(t, "noop", cfg.(*Config).Source.Type)
}

func TestDefaultSourcesIncludeJSON(t *testing.T) {
	sources := defaultSources()
	require.Contains(t, sources, "json")
	assert.Equal(t, "json", sources["json"].Type())
}

func TestNewFactoryWithOptions(t *testing.T) {
	mockFactory := lookupsource.NewSourceFactory(
		"mock",
		func() lookupsource.SourceConfig { return &mockSourceConfig{} },
		func(_ context.Context, _ lookupsource.CreateSettings, _ lookupsource.SourceConfig) (lookupsource.Source, error) {
			return lookupsource.NewSource(
				func(_ context.Context, key string) (any, bool, error) {
					return "mocked-" + key, true, nil
				},
				func() string { return "mock" },
				nil,
				nil,
			), nil
		},
	)

	factory := NewFactoryWithOptions(WithSources(mockFactory))

	cfg := factory.CreateDefaultConfig().(*Config)
	cfg.Source.Type = "mock"
	cfg.Lookups = []LookupConfig{testLookupConfig(`log.attributes["test.key"]`)}

	settings := processortest.NewNopSettings(metadata.Type)
	sink := consumertest.NewNop()

	proc, err := factory.CreateLogs(t.Context(), settings, cfg, sink)
	require.NoError(t, err)
	require.NotNil(t, proc)

	host := componenttest.NewNopHost()
	require.NoError(t, proc.Start(t.Context(), host))
	require.NoError(t, proc.Shutdown(t.Context()))
}

func TestFactoryCreatesLogsProcessor(t *testing.T) {
	factory := NewFactory()

	cfg := factory.CreateDefaultConfig().(*Config)
	cfg.Lookups = []LookupConfig{testLookupConfig(`log.attributes["test.key"]`)}

	settings := processortest.NewNopSettings(metadata.Type)

	proc, err := factory.CreateLogs(t.Context(), settings, cfg, consumertest.NewNop())
	require.NoError(t, err)
	require.NotNil(t, proc)

	host := componenttest.NewNopHost()
	require.NoError(t, proc.Start(t.Context(), host))
	require.NoError(t, proc.Shutdown(t.Context()))
}

func TestFactoryCreatesTracesProcessor(t *testing.T) {
	factory := NewFactory()

	cfg := factory.CreateDefaultConfig().(*Config)
	cfg.Lookups = []LookupConfig{testLookupConfig(`span.attributes["test.key"]`)}

	settings := processortest.NewNopSettings(metadata.Type)

	proc, err := factory.CreateTraces(t.Context(), settings, cfg, consumertest.NewNop())
	require.NoError(t, err)
	require.NotNil(t, proc)

	host := componenttest.NewNopHost()
	require.NoError(t, proc.Start(t.Context(), host))
	require.NoError(t, proc.Shutdown(t.Context()))
}

func TestFactoryCreatesMetricsProcessor(t *testing.T) {
	factory := NewFactory()

	cfg := factory.CreateDefaultConfig().(*Config)
	cfg.Lookups = []LookupConfig{testLookupConfig(`datapoint.attributes["test.key"]`)}

	settings := processortest.NewNopSettings(metadata.Type)

	proc, err := factory.CreateMetrics(t.Context(), settings, cfg, consumertest.NewNop())
	require.NoError(t, err)
	require.NotNil(t, proc)

	host := componenttest.NewNopHost()
	require.NoError(t, proc.Start(t.Context(), host))
	require.NoError(t, proc.Shutdown(t.Context()))
}

func TestFactoryParsesExperimentalConverters(t *testing.T) {
	const lambdaGateID = "ottl.functions.enableLambda"
	var wasEnabled bool
	featuregate.GlobalRegistry().VisitAll(func(g *featuregate.Gate) {
		if g.ID() == lambdaGateID {
			wasEnabled = g.IsEnabled()
		}
	})
	require.NoError(t, featuregate.GlobalRegistry().Set(lambdaGateID, true))
	t.Cleanup(func() {
		require.NoError(t, featuregate.GlobalRegistry().Set(lambdaGateID, wasEnabled))
	})

	factory := NewFactory()
	settings := processortest.NewNopSettings(metadata.Type)
	cfg := factory.CreateDefaultConfig().(*Config)

	cfg.Lookups = []LookupConfig{testLookupConfig(`When(() => true, log.attributes["test.key"], "fallback")`)}
	_, err := factory.CreateLogs(t.Context(), settings, cfg, consumertest.NewNop())
	require.NoError(t, err)

	cfg.Lookups = []LookupConfig{testLookupConfig(`When(() => true, span.attributes["test.key"], "fallback")`)}
	_, err = factory.CreateTraces(t.Context(), settings, cfg, consumertest.NewNop())
	require.NoError(t, err)

	cfg.Lookups = []LookupConfig{testLookupConfig(`When(() => true, datapoint.attributes["test.key"], "fallback")`)}
	_, err = factory.CreateMetrics(t.Context(), settings, cfg, consumertest.NewNop())
	require.NoError(t, err)
}

func TestFactoryUnknownSourceType(t *testing.T) {
	factory := NewFactory()

	cfg := factory.CreateDefaultConfig().(*Config)
	cfg.Source.Type = "unknown"
	cfg.Lookups = []LookupConfig{testLookupConfig(`log.attributes["test.key"]`)}

	settings := processortest.NewNopSettings(metadata.Type)

	_, err := factory.CreateLogs(t.Context(), settings, cfg, consumertest.NewNop())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unknown source type")
}

func TestWithSourcesReplacesDefaults(t *testing.T) {
	customFactory := lookupsource.NewSourceFactory(
		"custom",
		func() lookupsource.SourceConfig { return &mockSourceConfig{} },
		func(_ context.Context, _ lookupsource.CreateSettings, _ lookupsource.SourceConfig) (lookupsource.Source, error) {
			return lookupsource.NewSource(
				func(_ context.Context, _ string) (any, bool, error) {
					return nil, false, nil
				},
				func() string { return "custom" },
				nil,
				nil,
			), nil
		},
	)

	// WithSources should replace default sources (noop)
	factory := NewFactoryWithOptions(WithSources(customFactory))

	cfg := factory.CreateDefaultConfig().(*Config)
	cfg.Lookups = []LookupConfig{testLookupConfig(`log.attributes["test.key"]`)}

	// noop should not be available anymore
	cfg.Source.Type = "noop"

	settings := processortest.NewNopSettings(metadata.Type)
	_, err := factory.CreateLogs(t.Context(), settings, cfg, consumertest.NewNop())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unknown source type")

	// custom should be available
	cfg.Source.Type = "custom"
	proc, err := factory.CreateLogs(t.Context(), settings, cfg, consumertest.NewNop())
	require.NoError(t, err)
	require.NotNil(t, proc)
}

func TestWithSourcesSubsetOfBuiltInSources(t *testing.T) {
	factory := NewFactoryWithOptions(WithSources(noop.NewFactory(), dns.NewFactory()))

	cfg := factory.CreateDefaultConfig().(*Config)
	cfg.Lookups = []LookupConfig{testLookupConfig(`log.attributes["test.key"]`)}
	settings := processortest.NewNopSettings(metadata.Type)

	for _, sourceType := range []string{"noop", "dns"} {
		cfg.Source.Type = sourceType
		proc, err := factory.CreateLogs(t.Context(), settings, cfg, consumertest.NewNop())
		require.NoError(t, err, sourceType)
		require.NotNil(t, proc)
	}

	for _, sourceType := range []string{"yaml", "csv"} {
		cfg.Source.Type = sourceType
		_, err := factory.CreateLogs(t.Context(), settings, cfg, consumertest.NewNop())
		require.ErrorContains(t, err, "unknown source type", sourceType)
	}
}

func TestConfigValidation(t *testing.T) {
	tests := []struct {
		name    string
		cfg     *Config
		wantErr string
	}{
		{
			name:    "no lookups",
			cfg:     &Config{},
			wantErr: "at least one lookup",
		},
		{
			name: "missing key",
			cfg: &Config{
				Lookups: []LookupConfig{{
					Attributes: []AttributeMapping{{Destination: "test"}},
				}},
			},
			wantErr: "key is required",
		},
		{
			name: "missing attributes",
			cfg: &Config{
				Lookups: []LookupConfig{{Key: `log.attributes["test"]`}},
			},
			wantErr: "at least one attribute mapping",
		},
		{
			name: "missing destination",
			cfg: &Config{
				Lookups: []LookupConfig{{
					Key:        `log.attributes["test"]`,
					Attributes: []AttributeMapping{{Source: "field"}},
				}},
			},
			wantErr: "destination is required",
		},
		{
			name: "valid config",
			cfg: &Config{
				Source: SourceConfig{Type: "noop"},
				Lookups: []LookupConfig{{
					Key: `log.attributes["test.key"]`,
					Attributes: []AttributeMapping{
						{Destination: "test.result"},
					},
				}},
			},
			wantErr: "",
		},
		{
			name: "valid config with all options",
			cfg: &Config{
				Source: SourceConfig{Type: "noop"},
				Lookups: []LookupConfig{{
					Key:     `log.attributes["user.id"]`,
					Context: ContextRecord,
					Attributes: []AttributeMapping{
						{
							Source:      "name",
							Destination: "user.name",
							Default:     "Unknown",
						},
						{
							Source:      "role",
							Destination: "user.role",
							Context:     ContextResource,
						},
					},
				}},
			},
			wantErr: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.cfg.Validate()
			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestContextIDUnmarshalText(t *testing.T) {
	tests := []struct {
		input   string
		want    ContextID
		wantErr bool
	}{
		{"record", ContextRecord, false},
		{"RECORD", ContextRecord, false},
		{"Record", ContextRecord, false},
		{"resource", ContextResource, false},
		{"RESOURCE", ContextResource, false},
		{"invalid", "", true},
		{"", "", true},
	}

	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			var c ContextID
			err := c.UnmarshalText([]byte(tt.input))
			if tt.wantErr {
				require.Error(t, err)
				assert.Contains(t, err.Error(), "invalid context")
			} else {
				require.NoError(t, err)
				assert.Equal(t, tt.want, c)
			}
		})
	}
}

func TestKeyExpressionContextNames(t *testing.T) {
	// Each signal's parser must accept its own context-prefixed path forms and
	// reject bare paths (enforced by EnablePathContextNames).
	tests := []struct {
		name     string
		validKey string
		create   func(factory processor.Factory, cfg *Config) error
	}{
		{
			name:     "logs accepts log.attributes prefix",
			validKey: `log.attributes["k"]`,
			create: func(factory processor.Factory, cfg *Config) error {
				_, err := factory.CreateLogs(t.Context(), processortest.NewNopSettings(metadata.Type), cfg, consumertest.NewNop())
				return err
			},
		},
		{
			name:     "traces accepts span.attributes prefix",
			validKey: `span.attributes["k"]`,
			create: func(factory processor.Factory, cfg *Config) error {
				_, err := factory.CreateTraces(t.Context(), processortest.NewNopSettings(metadata.Type), cfg, consumertest.NewNop())
				return err
			},
		},
		{
			name:     "metrics accepts datapoint.attributes prefix",
			validKey: `datapoint.attributes["k"]`,
			create: func(factory processor.Factory, cfg *Config) error {
				_, err := factory.CreateMetrics(t.Context(), processortest.NewNopSettings(metadata.Type), cfg, consumertest.NewNop())
				return err
			},
		},
		{
			name:     "resource.attributes accepted by all — test with logs",
			validKey: `resource.attributes["k"]`,
			create: func(factory processor.Factory, cfg *Config) error {
				_, err := factory.CreateLogs(t.Context(), processortest.NewNopSettings(metadata.Type), cfg, consumertest.NewNop())
				return err
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			factory := NewFactory()
			cfg := factory.CreateDefaultConfig().(*Config)
			cfg.Lookups = []LookupConfig{{
				Key:        tt.validKey,
				Attributes: []AttributeMapping{{Destination: "test.result"}},
			}}
			require.NoError(t, tt.create(factory, cfg))
		})
	}

	t.Run("bare path rejected", func(t *testing.T) {
		factory := NewFactory()
		cfg := factory.CreateDefaultConfig().(*Config)
		cfg.Lookups = []LookupConfig{{
			Key:        `attributes["k"]`,
			Attributes: []AttributeMapping{{Destination: "test.result"}},
		}}
		_, err := factory.CreateLogs(t.Context(), processortest.NewNopSettings(metadata.Type), cfg, consumertest.NewNop())
		require.Error(t, err)
		assert.Contains(t, err.Error(), "missing context name")
	})
}

func TestInvalidKeyExpression(t *testing.T) {
	factory := NewFactory()

	cfg := factory.CreateDefaultConfig().(*Config)
	cfg.Lookups = []LookupConfig{{
		Key: `invalid!!!expression`,
		Attributes: []AttributeMapping{
			{Destination: "test.result"},
		},
	}}

	settings := processortest.NewNopSettings(metadata.Type)

	tests := []struct {
		name   string
		create func() error
	}{
		{
			name: "logs",
			create: func() error {
				_, err := factory.CreateLogs(t.Context(), settings, cfg, consumertest.NewNop())
				return err
			},
		},
		{
			name: "traces",
			create: func() error {
				_, err := factory.CreateTraces(t.Context(), settings, cfg, consumertest.NewNop())
				return err
			},
		},
		{
			name: "metrics",
			create: func() error {
				_, err := factory.CreateMetrics(t.Context(), settings, cfg, consumertest.NewNop())
				return err
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.create()
			require.Error(t, err)
			assert.Contains(t, err.Error(), "failed to parse key expression")
		})
	}
}

func TestFactory_CreateSource_ErrorPaths(t *testing.T) {
	ctx := t.Context()
	set := processortest.NewNopSettings(metadata.Type)

	f := &lookupProcessorFactory{
		sources: defaultSources(),
	}

	t.Run("mapstructure decode error", func(t *testing.T) {
		cfg := &Config{
			Source: SourceConfig{
				Type: "yaml",
				Config: map[string]any{
					"reload_interval": "not-a-duration",
				},
			},
		}

		_, err := f.createSource(ctx, set, cfg)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to decode config for source \"yaml\"")
	})

	t.Run("source validation error", func(t *testing.T) {
		csvFactory := csv.NewFactory()

		customFactory := &lookupProcessorFactory{
			sources: map[string]lookupsource.SourceFactory{
				"csv": csvFactory,
			},
		}

		cfg := &Config{
			Source: SourceConfig{
				Type: "csv",
				Config: map[string]any{
					"has_header": true,
					"delimiter":  ",",
					"key_column": "id",
				},
			},
		}

		_, err := customFactory.createSource(ctx, set, cfg)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "invalid config for source \"csv\"")
	})

	t.Run("empty source type falls back to noop", func(t *testing.T) {
		cfg := &Config{
			Source: SourceConfig{
				Type: "",
			},
		}

		source, err := f.createSource(ctx, set, cfg)
		require.NoError(t, err)
		assert.Equal(t, "noop", source.Type())
		require.NoError(t, source.Shutdown(ctx))
	})
}

// namedSourceFactory returns a source factory of the given type that records
// whether CreateSource was called, so tests can tell which factory won.
func namedSourceFactory(typ string, created *atomic.Bool) lookupsource.SourceFactory {
	return lookupsource.NewSourceFactory(
		typ,
		func() lookupsource.SourceConfig { return &mockSourceConfig{} },
		func(_ context.Context, _ lookupsource.CreateSettings, _ lookupsource.SourceConfig) (lookupsource.Source, error) {
			created.Store(true)
			return lookupsource.NewSource(
				func(_ context.Context, _ string) (any, bool, error) { return nil, false, nil },
				func() string { return typ },
				nil,
				nil,
			), nil
		},
	)
}

// sourceAvailable reports whether the factory knows the given source type.
func sourceAvailable(t *testing.T, factory processor.Factory, sourceType string) bool {
	t.Helper()
	cfg := factory.CreateDefaultConfig().(*Config)
	cfg.Source.Type = sourceType
	cfg.Lookups = []LookupConfig{testLookupConfig(`log.attributes["test.key"]`)}
	_, err := factory.CreateLogs(t.Context(), processortest.NewNopSettings(metadata.Type), cfg, consumertest.NewNop())
	return err == nil || !strings.Contains(err.Error(), "unknown source type")
}

func TestWithAdditionalSources(t *testing.T) {
	builtins := []string{"noop", "yaml", "csv", "dns"}

	tests := []struct {
		name        string
		options     func(a, b lookupsource.SourceFactory) []FactoryOption
		wantBuiltin bool
	}{
		{
			name: "additional only keeps built-ins",
			options: func(a, b lookupsource.SourceFactory) []FactoryOption {
				return []FactoryOption{WithAdditionalSources(a, b)}
			},
			wantBuiltin: true,
		},
		{
			name: "repeated additional calls accumulate",
			options: func(a, b lookupsource.SourceFactory) []FactoryOption {
				return []FactoryOption{WithAdditionalSources(a), WithAdditionalSources(b)}
			},
			wantBuiltin: true,
		},
		{
			name: "sources then additional",
			options: func(a, b lookupsource.SourceFactory) []FactoryOption {
				return []FactoryOption{WithSources(a), WithAdditionalSources(b)}
			},
			wantBuiltin: false,
		},
		{
			name: "additional then sources",
			options: func(a, b lookupsource.SourceFactory) []FactoryOption {
				return []FactoryOption{WithAdditionalSources(a), WithSources(b)}
			},
			wantBuiltin: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var aCreated, bCreated atomic.Bool
			a := namedSourceFactory("custom_a", &aCreated)
			b := namedSourceFactory("custom_b", &bCreated)
			factory := NewFactoryWithOptions(tt.options(a, b)...)

			assert.True(t, sourceAvailable(t, factory, "custom_a"))
			assert.True(t, sourceAvailable(t, factory, "custom_b"))
			assert.True(t, aCreated.Load())
			assert.True(t, bCreated.Load())
			for _, builtin := range builtins {
				assert.Equal(t, tt.wantBuiltin, sourceAvailable(t, factory, builtin), "built-in %q", builtin)
			}
		})
	}
}

func TestWithAdditionalSourcesOverridesBuiltin(t *testing.T) {
	var created atomic.Bool
	factory := NewFactoryWithOptions(WithAdditionalSources(namedSourceFactory("noop", &created)))

	require.True(t, sourceAvailable(t, factory, "noop"))
	assert.True(t, created.Load(), "custom noop factory should replace the built-in")
	assert.True(t, sourceAvailable(t, factory, "csv"), "other built-ins should remain")
}

func TestSourceOptionsLaterRegistrationWins(t *testing.T) {
	tests := []struct {
		name    string
		options func(first, second lookupsource.SourceFactory) []FactoryOption
	}{
		{
			name: "additional then sources",
			options: func(first, second lookupsource.SourceFactory) []FactoryOption {
				return []FactoryOption{WithAdditionalSources(first), WithSources(second)}
			},
		},
		{
			name: "sources then additional",
			options: func(first, second lookupsource.SourceFactory) []FactoryOption {
				return []FactoryOption{WithSources(first), WithAdditionalSources(second)}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var first, second atomic.Bool
			factory := NewFactoryWithOptions(tt.options(
				namedSourceFactory("custom", &first),
				namedSourceFactory("custom", &second),
			)...)

			require.True(t, sourceAvailable(t, factory, "custom"))
			assert.False(t, first.Load())
			assert.True(t, second.Load())
		})
	}
}

func TestFactory_CreateSource_RejectsUnknownSetting(t *testing.T) {
	f := &lookupProcessorFactory{sources: defaultSources()}
	tests := map[string]map[string]any{
		"yaml": {"path": "mappings.yaml"},
		"csv":  {"path": "mappings.csv", "key_column": "id"},
		"dns":  {"record_type": "A"},
	}
	for typ, raw := range tests {
		t.Run(typ, func(t *testing.T) {
			raw["not_a_setting"] = "x"
			cfg := &Config{Source: SourceConfig{Type: typ, Config: raw}}
			_, err := f.createSource(t.Context(), processortest.NewNopSettings(metadata.Type), cfg)
			require.ErrorContains(t, err, fmt.Sprintf("failed to decode config for source %q", typ))
			require.ErrorContains(t, err, "not_a_setting")
		})
	}
}

// pairList mimics collector config types such as configopaque.MapList that
// accept a map in YAML through their own confmap Unmarshal.
type pairList []string

func (p *pairList) Unmarshal(conf *confmap.Conf) error {
	for _, k := range conf.AllKeys() {
		*p = append(*p, fmt.Sprintf("%s=%v", k, conf.Get(k)))
	}
	slices.Sort(*p)
	return nil
}

type unmarshalerSourceConfig struct {
	Pairs pairList `mapstructure:"pairs"`
}

func (*unmarshalerSourceConfig) Validate() error { return nil }

func TestFactory_CreateSource_UsesConfmapUnmarshaler(t *testing.T) {
	var got *unmarshalerSourceConfig
	f := &lookupProcessorFactory{sources: map[string]lookupsource.SourceFactory{
		"test": lookupsource.NewSourceFactory(
			"test",
			func() lookupsource.SourceConfig { return &unmarshalerSourceConfig{} },
			func(_ context.Context, _ lookupsource.CreateSettings, cfg lookupsource.SourceConfig) (lookupsource.Source, error) {
				got = cfg.(*unmarshalerSourceConfig)
				return lookupsource.NewSource(nil, nil, nil, nil), nil
			},
		),
	}}
	cfg := &Config{Source: SourceConfig{Type: "test", Config: map[string]any{
		"pairs": map[string]any{"a": "1", "b": "2"},
	}}}
	_, err := f.createSource(t.Context(), processortest.NewNopSettings(metadata.Type), cfg)
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Equal(t, pairList{"a=1", "b=2"}, got.Pairs)
}
