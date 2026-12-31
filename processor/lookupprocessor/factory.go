// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package lookupprocessor // import "github.com/open-telemetry/opentelemetry-collector-contrib/processor/lookupprocessor"

import (
	"context"
	"fmt"
	"maps"

	"github.com/go-viper/mapstructure/v2"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/processor"
	"go.opentelemetry.io/collector/processor/processorhelper"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/contexts/ottldatapoint"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/contexts/ottllog"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/contexts/ottlspan"
	xprofilefuncs "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/contexts/xprofile/ottlfuncs"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/ottlfuncs"
	xottlfuncs "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/xottl/ottlfuncs"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/lookupprocessor/internal/metadata"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/lookupprocessor/lookupsource"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/lookupprocessor/source/csv"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/lookupprocessor/source/dns"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/lookupprocessor/source/json"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/lookupprocessor/source/noop"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/lookupprocessor/source/yaml"
)

var processorCapabilities = consumer.Capabilities{MutatesData: true}

var Type = metadata.Type

type FactoryOption func(*lookupProcessorFactory)

// WithSources registers custom source factories and removes the built-in
// sources (noop, yaml, csv, dns), so only explicitly registered sources are
// available. Subsequent calls merge with the previously registered sources.
// (Same pattern as transform processor's WithXxxFunctions)
//
// Sources registered with WithAdditionalSources are kept regardless of the
// order in which the two options are applied.
//
// Example:
//
//	lookupprocessor.NewFactoryWithOptions(
//	    lookupprocessor.WithSources(httplookup.NewFactory()),
//	)
func WithSources(factories ...lookupsource.SourceFactory) FactoryOption {
	return func(f *lookupProcessorFactory) {
		f.defaultSourcesOverridden = true
		f.registerSources(factories)
	}
}

// WithAdditionalSources registers custom source factories alongside the
// built-in sources instead of replacing them. A factory whose type matches a
// built-in source replaces that built-in. When the same type is registered more
// than once, by either WithAdditionalSources or WithSources, the last
// registration wins.
//
// Example:
//
//	lookupprocessor.NewFactoryWithOptions(
//	    lookupprocessor.WithAdditionalSources(httplookup.NewFactory()),
//	)
func WithAdditionalSources(factories ...lookupsource.SourceFactory) FactoryOption {
	return func(f *lookupProcessorFactory) {
		f.registerSources(factories)
	}
}

type lookupProcessorFactory struct {
	// sources is the effective set of sources, built once all options are applied.
	sources                  map[string]lookupsource.SourceFactory
	customSources            map[string]lookupsource.SourceFactory
	defaultSourcesOverridden bool
	sharedSources            *sharedSources
}

func (f *lookupProcessorFactory) registerSources(factories []lookupsource.SourceFactory) {
	for _, factory := range factories {
		f.customSources[factory.Type()] = factory
	}
}

func defaultSources() map[string]lookupsource.SourceFactory {
	return map[string]lookupsource.SourceFactory{
		"noop": noop.NewFactory(),
		"yaml": yaml.NewFactory(),
		"json": json.NewFactory(),
		"csv":  csv.NewFactory(),
		"dns":  dns.NewFactory(),
	}
}

func NewFactory() processor.Factory {
	return NewFactoryWithOptions()
}

// NewFactoryWithOptions creates a lookup processor factory with custom sources.
//
// Example (third-party HTTP source):
//
//	import (
//	    "github.com/open-telemetry/opentelemetry-collector-contrib/processor/lookupprocessor"
//	    "github.com/user/otel-lookup-http/httplookup"
//	)
//
//	factories.Processors[lookupprocessor.Type] = lookupprocessor.NewFactoryWithOptions(
//	    lookupprocessor.WithSources(httplookup.NewFactory()),
//	)
func NewFactoryWithOptions(options ...FactoryOption) processor.Factory {
	f := &lookupProcessorFactory{
		customSources: make(map[string]lookupsource.SourceFactory),
		sharedSources: newSharedSources(),
	}
	for _, opt := range options {
		opt(f)
	}
	f.sources = defaultSources()
	if f.defaultSourcesOverridden {
		clear(f.sources)
	}
	maps.Copy(f.sources, f.customSources)

	return processor.NewFactory(
		metadata.Type,
		f.createDefaultConfig,
		processor.WithLogs(f.createLogsProcessor, metadata.LogsStability),
		processor.WithTraces(f.createTracesProcessor, metadata.TracesStability),
		processor.WithMetrics(f.createMetricsProcessor, metadata.MetricsStability),
	)
}

func (*lookupProcessorFactory) createDefaultConfig() component.Config {
	return &Config{
		Source: SourceConfig{
			Type: "noop",
		},
	}
}

func (f *lookupProcessorFactory) createLogsProcessor(
	ctx context.Context,
	set processor.Settings,
	cfg component.Config,
	next consumer.Logs,
) (processor.Logs, error) {
	processorCfg := cfg.(*Config)

	parser, err := ottllog.NewParser(
		xottlfuncs.WithExperimentalConverters(xprofilefuncs.WithProfileConverters(ottlfuncs.StandardConverters[*ottllog.TransformContext]())),
		set.TelemetrySettings,
		ottllog.EnablePathContextNames(),
	)
	if err != nil {
		return nil, fmt.Errorf("failed to create OTTL parser: %w", err)
	}

	lookups, err := parseLookups(parser, processorCfg.Lookups)
	if err != nil {
		return nil, err
	}

	// Acquire the source after everything that can fail, so a processor
	// that fails to build does not hold the shared source.
	source, err := f.acquireSource(ctx, set, processorCfg)
	if err != nil {
		return nil, err
	}

	proc := &logsLookupProcessor{newLookupProcessor[*ottllog.TransformContext](source, lookups, set.Logger)}

	return processorhelper.NewLogs(
		ctx,
		set,
		cfg,
		next,
		proc.processLogs,
		processorhelper.WithCapabilities(processorCapabilities),
		processorhelper.WithStart(proc.Start),
		processorhelper.WithShutdown(proc.Shutdown),
	)
}

func (f *lookupProcessorFactory) createTracesProcessor(
	ctx context.Context,
	set processor.Settings,
	cfg component.Config,
	next consumer.Traces,
) (processor.Traces, error) {
	processorCfg := cfg.(*Config)

	parser, err := ottlspan.NewParser(
		xottlfuncs.WithExperimentalConverters(xprofilefuncs.WithProfileConverters(ottlfuncs.StandardConverters[*ottlspan.TransformContext]())),
		set.TelemetrySettings,
		ottlspan.EnablePathContextNames(),
	)
	if err != nil {
		return nil, fmt.Errorf("failed to create OTTL parser: %w", err)
	}

	lookups, err := parseLookups(parser, processorCfg.Lookups)
	if err != nil {
		return nil, err
	}

	// Acquire the source after everything that can fail, so a processor
	// that fails to build does not hold the shared source.
	source, err := f.acquireSource(ctx, set, processorCfg)
	if err != nil {
		return nil, err
	}

	proc := &tracesLookupProcessor{newLookupProcessor[*ottlspan.TransformContext](source, lookups, set.Logger)}

	return processorhelper.NewTraces(
		ctx,
		set,
		cfg,
		next,
		proc.processTraces,
		processorhelper.WithCapabilities(processorCapabilities),
		processorhelper.WithStart(proc.Start),
		processorhelper.WithShutdown(proc.Shutdown),
	)
}

func (f *lookupProcessorFactory) createMetricsProcessor(
	ctx context.Context,
	set processor.Settings,
	cfg component.Config,
	next consumer.Metrics,
) (processor.Metrics, error) {
	processorCfg := cfg.(*Config)

	parser, err := ottldatapoint.NewParser(
		xottlfuncs.WithExperimentalConverters(xprofilefuncs.WithProfileConverters(ottlfuncs.StandardConverters[*ottldatapoint.TransformContext]())),
		set.TelemetrySettings,
		ottldatapoint.EnablePathContextNames(),
	)
	if err != nil {
		return nil, fmt.Errorf("failed to create OTTL parser: %w", err)
	}

	lookups, err := parseLookups(parser, processorCfg.Lookups)
	if err != nil {
		return nil, err
	}

	// Acquire the source after everything that can fail, so a processor
	// that fails to build does not hold the shared source.
	source, err := f.acquireSource(ctx, set, processorCfg)
	if err != nil {
		return nil, err
	}

	proc := &metricsLookupProcessor{newLookupProcessor[*ottldatapoint.TransformContext](source, lookups, set.Logger)}

	return processorhelper.NewMetrics(
		ctx,
		set,
		cfg,
		next,
		proc.processMetrics,
		processorhelper.WithCapabilities(processorCapabilities),
		processorhelper.WithStart(proc.Start),
		processorhelper.WithShutdown(proc.Shutdown),
	)
}

// parsedLookup holds a lookup config with its pre-parsed OTTL key expression.
type parsedLookup[T any] struct {
	keyExpr    *ottl.ValueExpression[T]
	context    ContextID
	attributes []AttributeMapping
}

func parseLookups[T any](parser ottl.Parser[T], configs []LookupConfig) ([]parsedLookup[T], error) {
	lookups := make([]parsedLookup[T], len(configs))
	for i, cfg := range configs {
		keyExpr, err := parser.ParseValueExpression(cfg.Key)
		if err != nil {
			return nil, fmt.Errorf("lookups[%d]: failed to parse key expression %q: %w", i, cfg.Key, err)
		}
		lookups[i] = parsedLookup[T]{
			keyExpr:    keyExpr,
			context:    cfg.GetContext(),
			attributes: cfg.Attributes,
		}
	}
	return lookups, nil
}

// acquireSource returns the source shared by every processor built for this
// component instance, creating it for the first one.
func (f *lookupProcessorFactory) acquireSource(
	ctx context.Context,
	set processor.Settings,
	cfg *Config,
) (lookupsource.Source, error) {
	return f.sharedSources.acquire(sharedSourceKey{id: set.ID, cfg: cfg}, func() (lookupsource.Source, error) {
		return f.createSource(ctx, set, cfg)
	})
}

func (f *lookupProcessorFactory) createSource(
	ctx context.Context,
	set processor.Settings,
	cfg *Config,
) (lookupsource.Source, error) {
	sourceType := cfg.Source.Type
	if sourceType == "" {
		sourceType = "noop"
	}

	factory, ok := f.sources[sourceType]
	if !ok {
		return nil, fmt.Errorf("unknown source type %q", sourceType)
	}

	// Decode the raw source config captured by mapstructure's ",remain" tag
	// into the source's typed config struct. See SourceConfig for why this
	// is deferred to factory time rather than config unmarshal time.
	sourceCfg := factory.CreateDefaultConfig()
	if len(cfg.Source.Config) > 0 {
		decoder, err := mapstructure.NewDecoder(&mapstructure.DecoderConfig{
			TagName:          "mapstructure",
			Result:           sourceCfg,
			WeaklyTypedInput: true,
			DecodeHook: mapstructure.ComposeDecodeHookFunc(
				mapstructure.StringToTimeDurationHookFunc(),
			),
		})
		if err != nil {
			return nil, fmt.Errorf("failed to create decoder for source %q: %w", sourceType, err)
		}
		if err := decoder.Decode(cfg.Source.Config); err != nil {
			return nil, fmt.Errorf("failed to decode config for source %q: %w", sourceType, err)
		}
	}

	if err := sourceCfg.Validate(); err != nil {
		return nil, fmt.Errorf("invalid config for source %q: %w", sourceType, err)
	}

	createSettings := lookupsource.CreateSettings{
		TelemetrySettings: set.TelemetrySettings,
		BuildInfo:         set.BuildInfo,
	}

	return factory.CreateSource(ctx, createSettings, sourceCfg)
}
