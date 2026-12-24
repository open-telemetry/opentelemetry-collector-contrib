// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package filterprocessor // import "github.com/open-telemetry/opentelemetry-collector-contrib/processor/filterprocessor"

import (
	"errors"
	"fmt"
	"reflect"
	"strings"

	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/confmap"
	"go.uber.org/multierr"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/filter/filterottl"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/contexts/ottldatapoint"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/contexts/ottllog"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/contexts/ottlmetric"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/contexts/ottlresource"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/contexts/ottlspan"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/contexts/ottlspanevent"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/contexts/xprofile/ottlprofile"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/filterprocessor/internal/condition"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/filterprocessor/internal/metadata"
)

var (
	errProfileConditionsGateDisabled = errors.New("'profile_conditions' requires the 'processor.filter.enableProfiles' feature gate to be enabled")
	errProfilesConfigGateDisabled    = errors.New("'profiles' requires the 'processor.filter.enableProfiles' feature gate to be enabled")
)

// Config defines configuration for the Filter processor.
type Config struct {
	// ErrorMode determines how the processor reacts to errors that occur while processing an OTTL condition.
	// Valid values are `ignore` and `propagate`.
	// `ignore` means the processor ignores errors returned by conditions and continues on to the next condition. This is the recommended mode.
	// `propagate` means the processor returns the error up the pipeline.  This will result in the payload being dropped from the collector.
	// The default value is `ignore`.
	ErrorMode ottl.ErrorMode `mapstructure:"error_mode"`

	// Deprecated: use MetricConditions instead.
	Metrics MetricFilters `mapstructure:"metrics"`
	// Deprecated: use LogConditions instead.
	Logs LogFilters `mapstructure:"logs"`
	// Deprecated: use TraceConditions instead.
	Traces TraceFilters `mapstructure:"traces"`
	// Deprecated: use ProfileConditions instead.
	Profiles ProfileFilters `mapstructure:"profiles"`

	// MetricConditions configures the OTTL conditions used to drop metric data.
	MetricConditions []ContextConditions `mapstructure:"metric_conditions"`
	// LogConditions configures the OTTL conditions used to drop log data.
	LogConditions []ContextConditions `mapstructure:"log_conditions"`
	// TraceConditions configures the OTTL conditions used to drop trace data.
	TraceConditions []ContextConditions `mapstructure:"trace_conditions"`
	// ProfileConditions configures the OTTL conditions used to drop profile data.
	ProfileConditions []ContextConditions `mapstructure:"profile_conditions"`

	resourceFunctions  map[string]ottl.Factory[*ottlresource.TransformContext]
	dataPointFunctions map[string]ottl.Factory[*ottldatapoint.TransformContext]
	logFunctions       map[string]ottl.Factory[*ottllog.TransformContext]
	metricFunctions    map[string]ottl.Factory[*ottlmetric.TransformContext]
	spanEventFunctions map[string]ottl.Factory[*ottlspanevent.TransformContext]
	spanFunctions      map[string]ottl.Factory[*ottlspan.TransformContext]
	profileFunctions   map[string]ottl.Factory[*ottlprofile.TransformContext]
}

// MetricFilters filters by OTTL conditions.
//
// Deprecated: use Config.MetricConditions instead.
type MetricFilters struct {
	// ResourceConditions is a list of OTTL conditions for an ottlresource context.
	// If any condition resolves to true, the whole resource will be dropped.
	// Supports `and`, `or`, and `()`.
	//
	// Deprecated: use Config.MetricConditions instead.
	ResourceConditions []string `mapstructure:"resource"`

	// MetricConditions is a list of OTTL conditions for an ottlmetric context.
	// If any condition resolves to true, the metric will be dropped.
	// Supports `and`, `or`, and `()`.
	//
	// Deprecated: use Config.MetricConditions instead.
	MetricConditions []string `mapstructure:"metric"`

	// DataPointConditions is a list of OTTL conditions for an ottldatapoint context.
	// If any condition resolves to true, the datapoint will be dropped.
	// Supports `and`, `or`, and `()`.
	//
	// Deprecated: use Config.MetricConditions instead.
	DataPointConditions []string `mapstructure:"datapoint"`
}

// TraceFilters filters by OTTL conditions.
//
// Deprecated: use Config.TraceConditions instead.
type TraceFilters struct {
	// ResourceConditions is a list of OTTL conditions for an ottlresource context.
	// If any condition resolves to true, the whole resource will be dropped.
	// Supports `and`, `or`, and `()`.
	//
	// Deprecated: use Config.TraceConditions instead.
	ResourceConditions []string `mapstructure:"resource"`

	// SpanConditions is a list of OTTL conditions for an ottlspan context.
	// If any condition resolves to true, the span will be dropped.
	// Supports `and`, `or`, and `()`.
	//
	// Deprecated: use Config.TraceConditions instead.
	SpanConditions []string `mapstructure:"span"`

	// SpanEventConditions is a list of OTTL conditions for an ottlspanevent context.
	// If any condition resolves to true, the span event will be dropped.
	// Supports `and`, `or`, and `()`.
	//
	// Deprecated: use Config.TraceConditions instead.
	SpanEventConditions []string `mapstructure:"spanevent"`
}

// LogFilters filters by OTTL conditions.
//
// Deprecated: use Config.LogConditions instead.
type LogFilters struct {
	// ResourceConditions is a list of OTTL conditions for an ottlresource context.
	// If any condition resolves to true, the whole resource will be dropped.
	// Supports `and`, `or`, and `()`.
	//
	// Deprecated: use Config.LogConditions instead.
	ResourceConditions []string `mapstructure:"resource"`

	// LogConditions is a list of OTTL conditions for an ottllog context.
	// If any condition resolves to true, the log event will be dropped.
	// Supports `and`, `or`, and `()`.
	//
	// Deprecated: use Config.LogConditions instead.
	LogConditions []string `mapstructure:"log_record"`
}

// ProfileFilters filters by OTTL conditions.
//
// Deprecated: use Config.ProfileConditions instead.
type ProfileFilters struct {
	_ struct{} // prevent unkeyed literals

	// ResourceConditions is a list of OTTL conditions for an ottlresource context.
	// If any condition resolves to true, the whole resource will be dropped.
	// Supports `and`, `or`, and `()`.
	//
	// Deprecated: use Config.ProfileConditions instead.
	ResourceConditions []string `mapstructure:"resource"`

	// ProfileConditions is a list of OTTL conditions for an ottlprofile context.
	// If any condition resolves to true, the profile will be dropped.
	// Supports `and`, `or`, and `()`.
	//
	// Deprecated: use Config.ProfileConditions instead.
	ProfileConditions []string `mapstructure:"profile"`
}

var _ ottl.ConditionsGetter = (*ContextConditions)(nil)

// ContextID is the name of the OTTL context a group of conditions runs against.
type ContextID string

// The OTTL contexts that can be set on [ContextConditions.Context].
const (
	ContextIDResource  ContextID = "resource"
	ContextIDScope     ContextID = "scope"
	ContextIDSpan      ContextID = "span"
	ContextIDSpanEvent ContextID = "spanevent"
	ContextIDMetric    ContextID = "metric"
	ContextIDDataPoint ContextID = "datapoint"
	ContextIDLog       ContextID = "log"
	ContextIDProfile   ContextID = "profile"
)

// UnmarshalText sets the ContextID from its case-insensitive name and rejects unknown contexts.
func (c *ContextID) UnmarshalText(text []byte) error {
	str := ContextID(strings.ToLower(string(text)))
	switch str {
	case ContextIDResource, ContextIDScope, ContextIDSpan, ContextIDSpanEvent, ContextIDMetric, ContextIDDataPoint, ContextIDLog, ContextIDProfile:
		*c = str
		return nil
	default:
		return fmt.Errorf("unknown context %v", str)
	}
}

// ContextConditions is a group of OTTL conditions evaluated against the same context.
// Telemetry for which any of the conditions is true is dropped.
type ContextConditions struct {
	// Context is the OTTL context the conditions run against. When empty, it is inferred from the conditions.
	Context ContextID `mapstructure:"context"`
	// Conditions are the OTTL conditions to evaluate. Multiple conditions are combined with a logical OR.
	Conditions []string `mapstructure:"conditions"`
	// ErrorMode determines how the processor reacts to errors that occur while processing
	// this group of conditions. When provided, it overrides the default Config ErrorMode.
	ErrorMode ottl.ErrorMode `mapstructure:"error_mode"`
}

// GetConditions returns the group's OTTL conditions.
func (c ContextConditions) GetConditions() []string {
	return c.Conditions
}

func (c ContextConditions) toCondition() condition.ContextConditions {
	return condition.ContextConditions{
		Context:    condition.ContextID(c.Context),
		Conditions: c.Conditions,
		ErrorMode:  c.ErrorMode,
	}
}

// Unmarshal is used internally by mapstructure to parse the filterprocessor configuration (Config),
// adding support to structured and flat configuration styles.
// When the flat configuration style is used, all conditions are grouped into a ContextConditions
// object, with empty [ContextConditions.Context] value.
// On the other hand, structured configurations are parsed following the mapstructure Config format.
//
// Example of flat configuration:
//
//	log_conditions:
//	  - resource.attributes["key1"] == "value"
//	  - resource.attributes["key2"] == "value"
//
// Example of structured configuration:
//
//	log_conditions:
//	  - context: "resource"
//	    conditions:
//	      - attributes["key1"] == "value"
//	      - attributes["key2"] == "value"
func (cfg *Config) Unmarshal(conf *confmap.Conf) error {
	if conf == nil {
		return nil
	}

	contextConditionsFields := map[string]*[]ContextConditions{
		"trace_conditions":   &cfg.TraceConditions,
		"metric_conditions":  &cfg.MetricConditions,
		"log_conditions":     &cfg.LogConditions,
		"profile_conditions": &cfg.ProfileConditions,
	}

	contextConditionsPatch := map[string]any{}
	for fieldName := range contextConditionsFields {
		if !conf.IsSet(fieldName) {
			continue
		}
		rawVal := conf.Get(fieldName)
		values, ok := rawVal.([]any)
		if !ok {
			return fmt.Errorf("invalid %s type, expected: array, got: %t", fieldName, rawVal)
		}
		if len(values) == 0 {
			continue
		}

		conditionsConfigs := make([]any, 0, len(values))
		var basicConditions []any
		for _, value := range values {
			switch {
			case value == nil:
				return errors.New("condition cannot be empty")
			case reflect.TypeOf(value).Kind() == reflect.String:
				// Array of strings means it's a basic configuration style
				if len(conditionsConfigs) > 0 {
					return errors.New("configuring multiple configuration styles is not supported, please use only Basic configuration or only Advanced configuration")
				}
				basicConditions = append(basicConditions, value)
			default:
				if len(basicConditions) > 0 {
					return errors.New("configuring multiple configuration styles is not supported, please use only Basic configuration or only Advanced configuration")
				}
				conditionsConfigs = append(conditionsConfigs, value)
			}
		}

		if len(basicConditions) > 0 {
			conditionsConfigs = append(conditionsConfigs, map[string]any{"conditions": basicConditions})
		}

		contextConditionsPatch[fieldName] = conditionsConfigs
	}

	if len(contextConditionsPatch) > 0 {
		err := conf.Merge(confmap.NewFromStringMap(contextConditionsPatch))
		if err != nil {
			return err
		}
	}

	err := conf.Unmarshal(cfg)
	if err != nil {
		return err
	}

	return err
}

var _ component.Config = (*Config)(nil)

// Validate checks if the processor configuration is valid
func (cfg *Config) Validate() error {
	if err := cfg.validateInferredContextConfig(); err != nil {
		return err
	}
	return cfg.validateExplicitContextConfig()
}

func (cfg *Config) validateExplicitContextConfig() error {
	var errs error

	if cfg.Traces.ResourceConditions != nil {
		_, err := filterottl.NewBoolExprForResource(cfg.Traces.ResourceConditions, cfg.resourceFunctions, ottl.PropagateError, component.TelemetrySettings{Logger: zap.NewNop()})
		errs = multierr.Append(errs, err)
	}

	if cfg.Traces.SpanConditions != nil {
		_, err := filterottl.NewBoolExprForSpan(cfg.Traces.SpanConditions, cfg.spanFunctions, ottl.PropagateError, component.TelemetrySettings{Logger: zap.NewNop()})
		errs = multierr.Append(errs, err)
	}

	if cfg.Traces.SpanEventConditions != nil {
		_, err := filterottl.NewBoolExprForSpanEvent(cfg.Traces.SpanEventConditions, cfg.spanEventFunctions, ottl.PropagateError, component.TelemetrySettings{Logger: zap.NewNop()})
		errs = multierr.Append(errs, err)
	}

	if cfg.Metrics.ResourceConditions != nil {
		_, err := filterottl.NewBoolExprForResource(cfg.Metrics.ResourceConditions, cfg.resourceFunctions, ottl.PropagateError, component.TelemetrySettings{Logger: zap.NewNop()})
		errs = multierr.Append(errs, err)
	}

	if cfg.Metrics.MetricConditions != nil {
		_, err := filterottl.NewBoolExprForMetric(cfg.Metrics.MetricConditions, cfg.metricFunctions, ottl.PropagateError, component.TelemetrySettings{Logger: zap.NewNop()})
		errs = multierr.Append(errs, err)
	}

	if cfg.Metrics.DataPointConditions != nil {
		_, err := filterottl.NewBoolExprForDataPoint(cfg.Metrics.DataPointConditions, cfg.dataPointFunctions, ottl.PropagateError, component.TelemetrySettings{Logger: zap.NewNop()})
		errs = multierr.Append(errs, err)
	}

	if cfg.Logs.ResourceConditions != nil {
		_, err := filterottl.NewBoolExprForResource(cfg.Logs.ResourceConditions, cfg.resourceFunctions, ottl.PropagateError, component.TelemetrySettings{Logger: zap.NewNop()})
		errs = multierr.Append(errs, err)
	}

	if cfg.Logs.LogConditions != nil {
		_, err := filterottl.NewBoolExprForLog(cfg.Logs.LogConditions, cfg.logFunctions, ottl.PropagateError, component.TelemetrySettings{Logger: zap.NewNop()})
		errs = multierr.Append(errs, err)
	}

	if cfg.Profiles.ResourceConditions != nil || cfg.Profiles.ProfileConditions != nil {
		if !metadata.ProcessorFilterEnableProfilesFeatureGate.IsEnabled() {
			errs = multierr.Append(errs, errProfilesConfigGateDisabled)
		} else {
			if cfg.Profiles.ResourceConditions != nil {
				_, err := filterottl.NewBoolExprForResource(cfg.Profiles.ResourceConditions, cfg.resourceFunctions, ottl.PropagateError, component.TelemetrySettings{Logger: zap.NewNop()})
				errs = multierr.Append(errs, err)
			}

			if cfg.Profiles.ProfileConditions != nil {
				_, err := filterottl.NewBoolExprForProfile(cfg.Profiles.ProfileConditions, cfg.profileFunctions, ottl.PropagateError, component.TelemetrySettings{Logger: zap.NewNop()})
				errs = multierr.Append(errs, err)
			}
		}
	}

	return errs
}

func (cfg *Config) validateInferredContextConfig() error {
	// Remove the old format.
	// https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/41176
	if cfg.TraceConditions != nil && (cfg.Traces.ResourceConditions != nil || cfg.Traces.SpanConditions != nil || cfg.Traces.SpanEventConditions != nil) {
		return errors.New(`cannot use context inferred trace conditions "trace_conditions" and the settings "traces.resource", "traces.span", "traces.spanevent" at the same time`)
	}
	if cfg.MetricConditions != nil && (cfg.Metrics.ResourceConditions != nil || cfg.Metrics.MetricConditions != nil || cfg.Metrics.DataPointConditions != nil) {
		return errors.New(`cannot use context inferred metric conditions "metric_conditions" and the settings "metrics.resource", "metrics.metric", "metrics.datapoint" at the same time`)
	}
	if cfg.LogConditions != nil && (cfg.Logs.ResourceConditions != nil || cfg.Logs.LogConditions != nil) {
		return errors.New(`cannot use context inferred log conditions "log_conditions" and the settings "logs.resource", "logs.log_record" at the same time`)
	}
	if cfg.ProfileConditions != nil && (cfg.Profiles.ResourceConditions != nil || cfg.Profiles.ProfileConditions != nil) {
		return errors.New(`cannot use context inferred profile conditions "profile_conditions" and the settings "profiles.resource", "profiles.profile" at the same time`)
	}

	var errs error

	if len(cfg.TraceConditions) > 0 {
		pc, err := cfg.newTraceParserCollection(component.TelemetrySettings{Logger: zap.NewNop()})
		if err != nil {
			return err
		}
		for _, cs := range cfg.TraceConditions {
			_, err = pc.ParseContextConditions(cs.toCondition())
			if err != nil {
				errs = multierr.Append(errs, err)
			}
		}
	}

	if len(cfg.MetricConditions) > 0 {
		pc, err := cfg.newMetricParserCollection(component.TelemetrySettings{Logger: zap.NewNop()})
		if err != nil {
			return err
		}
		for _, cs := range cfg.MetricConditions {
			_, err = pc.ParseContextConditions(cs.toCondition())
			if err != nil {
				errs = multierr.Append(errs, err)
			}
		}
	}

	if len(cfg.LogConditions) > 0 {
		pc, err := cfg.newLogParserCollection(component.TelemetrySettings{Logger: zap.NewNop()})
		if err != nil {
			return err
		}
		for _, cs := range cfg.LogConditions {
			_, err = pc.ParseContextConditions(cs.toCondition())
			if err != nil {
				errs = multierr.Append(errs, err)
			}
		}
	}

	if len(cfg.ProfileConditions) > 0 {
		if !metadata.ProcessorFilterEnableProfilesFeatureGate.IsEnabled() {
			errs = multierr.Append(errs, errProfileConditionsGateDisabled)
		} else {
			pc, err := cfg.newProfileParserCollection(component.TelemetrySettings{Logger: zap.NewNop()})
			if err != nil {
				return err
			}
			for _, cs := range cfg.ProfileConditions {
				_, err = pc.ParseContextConditions(cs.toCondition())
				if err != nil {
					errs = multierr.Append(errs, err)
				}
			}
		}
	}
	return errs
}

func (cfg *Config) newTraceParserCollection(telemetrySettings component.TelemetrySettings) (*condition.TraceParserCollection, error) {
	return condition.NewTraceParserCollection(telemetrySettings,
		condition.WithSpanParser(cfg.spanFunctions),
		condition.WithSpanEventParser(cfg.spanEventFunctions),
		condition.WithTraceErrorMode(cfg.ErrorMode),
		condition.WithTraceCommonParsers(cfg.resourceFunctions),
	)
}

func (cfg *Config) newMetricParserCollection(telemetrySettings component.TelemetrySettings) (*condition.MetricParserCollection, error) {
	return condition.NewMetricParserCollection(telemetrySettings,
		condition.WithMetricParser(cfg.metricFunctions),
		condition.WithDataPointParser(cfg.dataPointFunctions),
		condition.WithMetricErrorMode(cfg.ErrorMode),
		condition.WithMetricCommonParsers(cfg.resourceFunctions),
	)
}

func (cfg *Config) newLogParserCollection(telemetrySettings component.TelemetrySettings) (*condition.LogParserCollection, error) {
	return condition.NewLogParserCollection(telemetrySettings,
		condition.WithLogParser(cfg.logFunctions),
		condition.WithLogErrorMode(cfg.ErrorMode),
		condition.WithLogCommonParsers(cfg.resourceFunctions),
	)
}

func (cfg *Config) newProfileParserCollection(telemetrySettings component.TelemetrySettings) (*condition.ProfileParserCollection, error) {
	return condition.NewProfileParserCollection(telemetrySettings,
		condition.WithProfileParser(cfg.profileFunctions),
		condition.WithProfileErrorMode(cfg.ErrorMode),
		condition.WithProfileCommonParsers(cfg.resourceFunctions),
	)
}
