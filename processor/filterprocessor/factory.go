// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package filterprocessor // import "github.com/open-telemetry/opentelemetry-collector-contrib/processor/filterprocessor"

import (
	"context"
	"errors"

	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/consumer/xconsumer"
	"go.opentelemetry.io/collector/processor"
	"go.opentelemetry.io/collector/processor/processorhelper"
	"go.opentelemetry.io/collector/processor/processorhelper/xprocessorhelper"
	"go.opentelemetry.io/collector/processor/xprocessor"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/contexts/ottldatapoint"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/contexts/ottllog"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/contexts/ottlmetric"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/contexts/ottlresource"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/contexts/ottlspan"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/contexts/ottlspanevent"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/filterprocessor/internal/factoryoptions"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/filterprocessor/internal/metadata"
)

var (
	processorCapabilities   = consumer.Capabilities{MutatesData: true}
	errProfilesGateDisabled = errors.New("the profiles signal requires the 'processor.filter.enableProfiles' feature gate to be enabled")
)

type filterProcessorFactory struct {
	factoryoptions.Options
}

// FactoryOption configures the OTTL functions registered by NewFactoryWithOptions.
type FactoryOption func(options *factoryoptions.Options)

// WithResourceFunctions will override the default OTTL resource context functions with the provided resourceFunctions in resulting processor.
// Subsequent uses of WithResourceFunctions will merge the provided resourceFunctions with the previously registered functions.
func WithResourceFunctions(resourceFunctions []ottl.Factory[*ottlresource.TransformContext]) FactoryOption {
	return func(options *factoryoptions.Options) {
		if !options.DefaultResourceFunctionsOverridden {
			options.ResourceFunctions = map[string]ottl.Factory[*ottlresource.TransformContext]{}
			options.DefaultResourceFunctionsOverridden = true
		}
		options.ResourceFunctions = factoryoptions.MergeFunctionsToMap(options.ResourceFunctions, resourceFunctions)
	}
}

// WithDataPointFunctions will override the default OTTL datapoint context functions with the provided dataPointFunctions in resulting processor.
// Subsequent uses of WithDataPointFunctions will merge the provided dataPointFunctions with the previously registered functions.
func WithDataPointFunctions(dataPointFunctions []ottl.Factory[*ottldatapoint.TransformContext]) FactoryOption {
	return func(options *factoryoptions.Options) {
		if !options.DefaultDataPointFunctionsOverridden {
			options.DataPointFunctions = map[string]ottl.Factory[*ottldatapoint.TransformContext]{}
			options.DefaultDataPointFunctionsOverridden = true
		}
		options.DataPointFunctions = factoryoptions.MergeFunctionsToMap(options.DataPointFunctions, dataPointFunctions)
	}
}

// WithLogFunctions will override the default OTTL log context functions with the provided logFunctions in the resulting processor.
// Subsequent uses of WithLogFunctions will merge the provided logFunctions with the previously registered functions.
func WithLogFunctions(logFunctions []ottl.Factory[*ottllog.TransformContext]) FactoryOption {
	return func(options *factoryoptions.Options) {
		if !options.DefaultLogFunctionsOverridden {
			options.LogFunctions = map[string]ottl.Factory[*ottllog.TransformContext]{}
			options.DefaultLogFunctionsOverridden = true
		}
		options.LogFunctions = factoryoptions.MergeFunctionsToMap(options.LogFunctions, logFunctions)
	}
}

// WithMetricFunctions will override the default OTTL metric context functions with the provided metricFunctions in the resulting processor.
// Subsequent uses of WithMetricFunctions will merge the provided metricFunctions with the previously registered functions.
func WithMetricFunctions(metricFunctions []ottl.Factory[*ottlmetric.TransformContext]) FactoryOption {
	return func(options *factoryoptions.Options) {
		if !options.DefaultMetricFunctionsOverridden {
			options.MetricFunctions = map[string]ottl.Factory[*ottlmetric.TransformContext]{}
			options.DefaultMetricFunctionsOverridden = true
		}
		options.MetricFunctions = factoryoptions.MergeFunctionsToMap(options.MetricFunctions, metricFunctions)
	}
}

// WithSpanEventFunctions will override the default OTTL spanevent context functions with the provided spanEventFunctions in the resulting processor.
// Subsequent uses of WithSpanEventFunctions will merge the provided spanEventFunctions with the previously registered functions.
func WithSpanEventFunctions(spanEventFunctions []ottl.Factory[*ottlspanevent.TransformContext]) FactoryOption {
	return func(options *factoryoptions.Options) {
		if !options.DefaultSpanEventFunctionsOverridden {
			options.SpanEventFunctions = map[string]ottl.Factory[*ottlspanevent.TransformContext]{}
			options.DefaultSpanEventFunctionsOverridden = true
		}
		options.SpanEventFunctions = factoryoptions.MergeFunctionsToMap(options.SpanEventFunctions, spanEventFunctions)
	}
}

// WithSpanFunctions will override the default OTTL span context functions with the provided spanFunctions in the resulting processor.
// Subsequent uses of WithSpanFunctions will merge the provided spanFunctions with the previously registered functions.
func WithSpanFunctions(spanFunctions []ottl.Factory[*ottlspan.TransformContext]) FactoryOption {
	return func(options *factoryoptions.Options) {
		if !options.DefaultSpanFunctionsOverridden {
			options.SpanFunctions = map[string]ottl.Factory[*ottlspan.TransformContext]{}
			options.DefaultSpanFunctionsOverridden = true
		}
		options.SpanFunctions = factoryoptions.MergeFunctionsToMap(options.SpanFunctions, spanFunctions)
	}
}

// NewFactory returns a new factory for the Filter processor.
func NewFactory() processor.Factory {
	return NewFactoryWithOptions()
}

// NewFactoryWithOptions can receive FactoryOption like With*Functions to register non-default OTTL functions in the resulting processor.
func NewFactoryWithOptions(options ...FactoryOption) processor.Factory {
	f := &filterProcessorFactory{
		Options: factoryoptions.Options{
			ResourceFunctions:  defaultResourceFunctionsMap(),
			DataPointFunctions: defaultDataPointFunctionsMap(),
			LogFunctions:       defaultLogFunctionsMap(),
			MetricFunctions:    defaultMetricFunctionsMap(),
			SpanEventFunctions: defaultSpanEventFunctionsMap(),
			SpanFunctions:      defaultSpanFunctionsMap(),
			ProfileFunctions:   defaultProfileFunctionsMap(),
		},
	}
	for _, o := range options {
		o(&f.Options)
	}

	return xprocessor.NewFactory(
		metadata.Type,
		f.createDefaultConfig,
		xprocessor.WithLogs(f.createLogsProcessor, metadata.LogsStability),
		xprocessor.WithTraces(f.createTracesProcessor, metadata.TracesStability),
		xprocessor.WithMetrics(f.createMetricsProcessor, metadata.MetricsStability),
		xprocessor.WithProfiles(f.createProfilesProcessor, metadata.ProfilesStability),
	)
}

func (f *filterProcessorFactory) createDefaultConfig() component.Config {
	return &Config{
		ErrorMode:          ottl.IgnoreError,
		resourceFunctions:  f.ResourceFunctions,
		dataPointFunctions: f.DataPointFunctions,
		logFunctions:       f.LogFunctions,
		metricFunctions:    f.MetricFunctions,
		spanEventFunctions: f.SpanEventFunctions,
		spanFunctions:      f.SpanFunctions,
		profileFunctions:   f.ProfileFunctions,
	}
}

func (f *filterProcessorFactory) createMetricsProcessor(
	ctx context.Context,
	set processor.Settings,
	cfg component.Config,
	nextConsumer consumer.Metrics,
) (processor.Metrics, error) {
	if f.DefaultResourceFunctionsOverridden || f.DefaultDataPointFunctionsOverridden || f.DefaultMetricFunctionsOverridden {
		set.Logger.Debug("non-default OTTL metric functions have been registered in the \"filter\" processor",
			zap.Bool("resource", f.DefaultResourceFunctionsOverridden),
			zap.Bool("metric", f.DefaultMetricFunctionsOverridden),
			zap.Bool("datapoint", f.DefaultDataPointFunctionsOverridden),
		)
	}
	fp, err := newFilterMetricProcessor(set, cfg.(*Config))
	if err != nil {
		return nil, err
	}
	return processorhelper.NewMetrics(
		ctx,
		set,
		cfg,
		nextConsumer,
		fp.processMetrics,
		processorhelper.WithCapabilities(processorCapabilities),
	)
}

func (f *filterProcessorFactory) createLogsProcessor(
	ctx context.Context,
	set processor.Settings,
	cfg component.Config,
	nextConsumer consumer.Logs,
) (processor.Logs, error) {
	if f.DefaultResourceFunctionsOverridden || f.DefaultLogFunctionsOverridden {
		set.Logger.Debug("non-default OTTL log functions have been registered in the \"filter\" processor",
			zap.Bool("resource", f.DefaultResourceFunctionsOverridden),
			zap.Bool("log", f.DefaultLogFunctionsOverridden),
		)
	}
	fp, err := newFilterLogsProcessor(set, cfg.(*Config))
	if err != nil {
		return nil, err
	}
	return processorhelper.NewLogs(
		ctx,
		set,
		cfg,
		nextConsumer,
		fp.processLogs,
		processorhelper.WithCapabilities(processorCapabilities),
	)
}

func (f *filterProcessorFactory) createTracesProcessor(
	ctx context.Context,
	set processor.Settings,
	cfg component.Config,
	nextConsumer consumer.Traces,
) (processor.Traces, error) {
	if f.DefaultResourceFunctionsOverridden || f.DefaultSpanEventFunctionsOverridden || f.DefaultSpanFunctionsOverridden {
		set.Logger.Debug("non-default OTTL trace functions have been registered in the \"filter\" processor",
			zap.Bool("resource", f.DefaultResourceFunctionsOverridden),
			zap.Bool("span", f.DefaultSpanFunctionsOverridden),
			zap.Bool("spanevent", f.DefaultSpanEventFunctionsOverridden),
		)
	}
	fp, err := newFilterSpansProcessor(set, cfg.(*Config))
	if err != nil {
		return nil, err
	}
	return processorhelper.NewTraces(
		ctx,
		set,
		cfg,
		nextConsumer,
		fp.processTraces,
		processorhelper.WithCapabilities(processorCapabilities),
	)
}

func (f *filterProcessorFactory) createProfilesProcessor(
	ctx context.Context,
	set processor.Settings,
	cfg component.Config,
	nextConsumer xconsumer.Profiles,
) (xprocessor.Profiles, error) {
	if !metadata.ProcessorFilterEnableProfilesFeatureGate.IsEnabled() {
		return nil, errProfilesGateDisabled
	}
	if f.DefaultResourceFunctionsOverridden || f.DefaultProfileFunctionsOverridden {
		set.Logger.Debug("non-default OTTL profile functions have been registered in the \"filter\" processor",
			zap.Bool("resource", f.DefaultResourceFunctionsOverridden),
			zap.Bool("profile", f.DefaultProfileFunctionsOverridden),
		)
	}
	fp, err := newFilterProfilesProcessor(set, cfg.(*Config))
	if err != nil {
		return nil, err
	}
	return xprocessorhelper.NewProfiles(
		ctx,
		set,
		cfg,
		nextConsumer,
		fp.processProfiles,
		xprocessorhelper.WithCapabilities(processorCapabilities),
	)
}
