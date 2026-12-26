// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package common // import "github.com/open-telemetry/opentelemetry-collector-contrib/processor/transformprocessor/internal/common"

import (
	"context"
	"maps"

	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/pprofile"
	"go.opentelemetry.io/collector/pdata/ptrace"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/filter/expr"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/filter/filterottl"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/contexts/ottlresource"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/contexts/ottlscope"
)

var _ baseContext = &resourceStatements{}

type resourceStatements struct {
	ottl.StatementSequence[*ottlresource.TransformContext]
	expr.BoolExpr[*ottlresource.TransformContext]
}

func (resourceStatements) Context() ContextID {
	return Resource
}

func (r resourceStatements) ConsumeTraces(ctx context.Context, td ptrace.Traces, cache *pcommon.Map) error {
	for _, rspans := range td.ResourceSpans().All() {
		tCtx := ottlresource.NewTransformContext(rspans.Resource(), rspans, ottlresource.WithCache(cache))
		condition, err := r.Eval(ctx, tCtx)
		if err != nil {
			tCtx.Close()
			return err
		}
		if condition {
			err = r.Execute(ctx, tCtx)
			if err != nil {
				tCtx.Close()
				return err
			}
		}
		tCtx.Close()
	}
	return nil
}

func (r resourceStatements) ConsumeMetrics(ctx context.Context, md pmetric.Metrics, cache *pcommon.Map) error {
	for _, rmetrics := range md.ResourceMetrics().All() {
		tCtx := ottlresource.NewTransformContext(rmetrics.Resource(), rmetrics, ottlresource.WithCache(cache))
		condition, err := r.Eval(ctx, tCtx)
		if err != nil {
			tCtx.Close()
			return err
		}
		if condition {
			err = r.Execute(ctx, tCtx)
			if err != nil {
				tCtx.Close()
				return err
			}
		}
		tCtx.Close()
	}
	return nil
}

func (r resourceStatements) ConsumeLogs(ctx context.Context, ld plog.Logs, cache *pcommon.Map) error {
	for _, rlogs := range ld.ResourceLogs().All() {
		tCtx := ottlresource.NewTransformContext(rlogs.Resource(), rlogs, ottlresource.WithCache(cache))
		condition, err := r.Eval(ctx, tCtx)
		if err != nil {
			tCtx.Close()
			return err
		}
		if condition {
			err = r.Execute(ctx, tCtx)
			if err != nil {
				tCtx.Close()
				return err
			}
		}
		tCtx.Close()
	}
	return nil
}

func (r resourceStatements) ConsumeProfiles(ctx context.Context, ld pprofile.Profiles, cache *pcommon.Map) error {
	for _, rprofiles := range ld.ResourceProfiles().All() {
		tCtx := ottlresource.NewTransformContext(rprofiles.Resource(), rprofiles, ottlresource.WithCache(cache))
		condition, err := r.Eval(ctx, tCtx)
		if err != nil {
			tCtx.Close()
			return err
		}
		if condition {
			err = r.Execute(ctx, tCtx)
			if err != nil {
				tCtx.Close()
				return err
			}
		}
		tCtx.Close()
	}
	return nil
}

var _ baseContext = &scopeStatements{}

type scopeStatements struct {
	ottl.StatementSequence[*ottlscope.TransformContext]
	expr.BoolExpr[*ottlscope.TransformContext]
}

func (scopeStatements) Context() ContextID {
	return Scope
}

func (s scopeStatements) ConsumeTraces(ctx context.Context, td ptrace.Traces, cache *pcommon.Map) error {
	for _, rspans := range td.ResourceSpans().All() {
		for _, sspans := range rspans.ScopeSpans().All() {
			tCtx := ottlscope.NewTransformContext(sspans.Scope(), rspans.Resource(), sspans, rspans, ottlscope.WithCache(cache))
			condition, err := s.Eval(ctx, tCtx)
			if err != nil {
				tCtx.Close()
				return err
			}
			if condition {
				err = s.Execute(ctx, tCtx)
				if err != nil {
					tCtx.Close()
					return err
				}
			}
			tCtx.Close()
		}
	}
	return nil
}

func (s scopeStatements) ConsumeMetrics(ctx context.Context, md pmetric.Metrics, cache *pcommon.Map) error {
	for _, rmetrics := range md.ResourceMetrics().All() {
		for _, smetrics := range rmetrics.ScopeMetrics().All() {
			tCtx := ottlscope.NewTransformContext(smetrics.Scope(), rmetrics.Resource(), smetrics, rmetrics, ottlscope.WithCache(cache))
			condition, err := s.Eval(ctx, tCtx)
			if err != nil {
				tCtx.Close()
				return err
			}
			if condition {
				err = s.Execute(ctx, tCtx)
				if err != nil {
					tCtx.Close()
					return err
				}
			}
			tCtx.Close()
		}
	}
	return nil
}

func (s scopeStatements) ConsumeLogs(ctx context.Context, ld plog.Logs, cache *pcommon.Map) error {
	for _, rlogs := range ld.ResourceLogs().All() {
		for _, slogs := range rlogs.ScopeLogs().All() {
			tCtx := ottlscope.NewTransformContext(slogs.Scope(), rlogs.Resource(), slogs, rlogs, ottlscope.WithCache(cache))
			condition, err := s.Eval(ctx, tCtx)
			if err != nil {
				tCtx.Close()
				return err
			}
			if condition {
				err := s.Execute(ctx, tCtx)
				if err != nil {
					tCtx.Close()
					return err
				}
			}
			tCtx.Close()
		}
	}
	return nil
}

func (s scopeStatements) ConsumeProfiles(ctx context.Context, ld pprofile.Profiles, cache *pcommon.Map) error {
	for _, rprofiles := range ld.ResourceProfiles().All() {
		for _, sprofiles := range rprofiles.ScopeProfiles().All() {
			tCtx := ottlscope.NewTransformContext(sprofiles.Scope(), rprofiles.Resource(), sprofiles, rprofiles, ottlscope.WithCache(cache))
			condition, err := s.Eval(ctx, tCtx)
			if err != nil {
				tCtx.Close()
				return err
			}
			if condition {
				err = s.Execute(ctx, tCtx)
				if err != nil {
					tCtx.Close()
					return err
				}
			}
			tCtx.Close()
		}
	}
	return nil
}

type baseContext interface {
	TracesConsumer
	MetricsConsumer
	LogsConsumer
	ProfilesConsumer
}

// withCommonContextParsers registers the resource and scope context parsers, which are common to all signals.
// A nil functions map registers the default functions of that context.
func withCommonContextParsers[R any](
	resourceFunctions map[string]ottl.Factory[*ottlresource.TransformContext],
	scopeFunctions map[string]ottl.Factory[*ottlscope.TransformContext],
) ottl.ParserCollectionOption[R] {
	return func(pc *ottl.ParserCollection[R]) error {
		if resourceFunctions == nil {
			resourceFunctions = ResourceFunctions()
		}
		if scopeFunctions == nil {
			scopeFunctions = ScopeFunctions()
		}
		rp, err := ottlresource.NewParser(resourceFunctions, pc.Settings(), ottlresource.EnablePathContextNames())
		if err != nil {
			return err
		}
		sp, err := ottlscope.NewParser(scopeFunctions, pc.Settings(), ottlscope.EnablePathContextNames())
		if err != nil {
			return err
		}

		err = ottl.WithParserCollectionContext(ottlresource.ContextName, &rp, ottl.WithStatementConverter(withFunctions(parseResourceContextStatements[R], resourceFunctions)))(pc)
		if err != nil {
			return err
		}

		err = ottl.WithParserCollectionContext(ottlscope.ContextName, &sp, ottl.WithStatementConverter(withFunctions(parseScopeContextStatements[R], scopeFunctions)))(pc)
		if err != nil {
			return err
		}

		return nil
	}
}

// withFunctions adapts convert to an ottl.ParsedStatementsConverter, giving it access to the functions registered
// for the context, so they can also be used in global conditions.
func withFunctions[K, R any](
	convert func(*ottl.ParserCollection[R], ottl.StatementsGetter, []*ottl.Statement[K], map[string]ottl.Factory[K]) (R, error),
	functions map[string]ottl.Factory[K],
) ottl.ParsedStatementsConverter[K, R] {
	return func(pc *ottl.ParserCollection[R], statements ottl.StatementsGetter, parsedStatements []*ottl.Statement[K]) (R, error) {
		return convert(pc, statements, parsedStatements, functions)
	}
}

func parseResourceContextStatements[R any](
	pc *ottl.ParserCollection[R],
	statements ottl.StatementsGetter,
	parsedStatements []*ottl.Statement[*ottlresource.TransformContext],
	functions map[string]ottl.Factory[*ottlresource.TransformContext],
) (R, error) {
	contextStatements, err := toContextStatements(statements)
	if err != nil {
		return *new(R), err
	}
	errorMode := pc.ErrorMode()
	if contextStatements.ErrorMode != "" {
		errorMode = contextStatements.ErrorMode
	}
	var parserOptions []ottl.Option[*ottlresource.TransformContext]
	if contextStatements.Context == "" {
		parserOptions = append(parserOptions, ottlresource.EnablePathContextNames())
	}
	globalExpr, errGlobalBoolExpr := parseGlobalExpr(filterottl.NewBoolExprForResourceWithOptions, contextStatements.Conditions, errorMode, pc.Settings(), filterottl.StandardResourceFuncs(), functions, parserOptions)
	if errGlobalBoolExpr != nil {
		return *new(R), errGlobalBoolExpr
	}
	rStatements := ottlresource.NewStatementSequence(parsedStatements, pc.Settings(), ottlresource.WithStatementSequenceErrorMode(errorMode))
	result := baseContext(resourceStatements{rStatements, globalExpr})
	return result.(R), nil
}

func parseScopeContextStatements[R any](
	pc *ottl.ParserCollection[R],
	statements ottl.StatementsGetter,
	parsedStatements []*ottl.Statement[*ottlscope.TransformContext],
	functions map[string]ottl.Factory[*ottlscope.TransformContext],
) (R, error) {
	contextStatements, err := toContextStatements(statements)
	if err != nil {
		return *new(R), err
	}
	errorMode := pc.ErrorMode()
	if contextStatements.ErrorMode != "" {
		errorMode = contextStatements.ErrorMode
	}
	var parserOptions []ottl.Option[*ottlscope.TransformContext]
	if contextStatements.Context == "" {
		parserOptions = append(parserOptions, ottlscope.EnablePathContextNames())
	}
	globalExpr, errGlobalBoolExpr := parseGlobalExpr(filterottl.NewBoolExprForScopeWithOptions, contextStatements.Conditions, errorMode, pc.Settings(), filterottl.StandardScopeFuncs(), functions, parserOptions)
	if errGlobalBoolExpr != nil {
		return *new(R), errGlobalBoolExpr
	}
	sStatements := ottlscope.NewStatementSequence(parsedStatements, pc.Settings(), ottlscope.WithStatementSequenceErrorMode(errorMode))
	result := baseContext(scopeStatements{sStatements, globalExpr})
	return result.(R), nil
}

func parseGlobalExpr[K, O any](
	boolExprFunc func([]string, map[string]ottl.Factory[K], ottl.ErrorMode, component.TelemetrySettings, []O) (*ottl.ConditionSequence[K], error),
	conditions []string,
	errorMode ottl.ErrorMode,
	settings component.TelemetrySettings,
	standardFuncs map[string]ottl.Factory[K],
	contextFuncs map[string]ottl.Factory[K],
	parserOptions []O,
) (expr.BoolExpr[K], error) {
	if len(conditions) > 0 {
		// Keep the standard functions available even if the context functions were overridden without them.
		// On name conflicts, the context functions take precedence, as they are the ones used by the statements.
		functions := maps.Clone(standardFuncs)
		maps.Copy(functions, contextFuncs)
		return boolExprFunc(conditions, functions, errorMode, settings, parserOptions)
	}
	// By default, set the global expression to always true unless conditions are specified.
	return expr.AlwaysTrue[K](), nil
}
