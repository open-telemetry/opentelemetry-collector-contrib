// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package ottl_test

import (
	"context"
	"fmt"
	"strconv"
	"testing"

	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/ptrace"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/contexts/ottldatapoint"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/contexts/ottllog"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/contexts/ottlmetric"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/contexts/ottlspan"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/ottlfuncs"
)

const benchmarkContextPoolSize = 32

var (
	parserStatementsCountSink int
	conditionSequenceResult   bool
)

var noopObserver = ottl.SequenceObserver{OnError: func(context.Context, error) {}}

func BenchmarkParserParseStatements(b *testing.B) {
	settings := componenttest.NewNopTelemetrySettings()

	logParser, err := ottllog.NewParser(ottlfuncs.StandardFuncs[*ottllog.TransformContext](), settings, ottllog.EnablePathContextNames())
	if err != nil {
		b.Fatalf("failed to create log parser: %v", err)
	}

	spanParser, err := ottlspan.NewParser(ottlfuncs.StandardFuncs[*ottlspan.TransformContext](), settings, ottlspan.EnablePathContextNames())
	if err != nil {
		b.Fatalf("failed to create span parser: %v", err)
	}

	metricParser, err := ottlmetric.NewParser(ottlfuncs.StandardFuncs[*ottlmetric.TransformContext](), settings, ottlmetric.EnablePathContextNames())
	if err != nil {
		b.Fatalf("failed to create metric parser: %v", err)
	}

	logScenarios := []struct {
		name       string
		statements []string
	}{
		{name: "small", statements: buildLogStatements(10)},
		{name: "medium", statements: buildLogStatements(50)},
		{name: "large", statements: buildLogStatements(200)},
	}

	for _, scenario := range logScenarios {
		b.Run("logs/"+scenario.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				parsed, err := logParser.ParseStatements(scenario.statements)
				if err != nil {
					b.Fatalf("failed to parse log statements: %v", err)
				}
				parserStatementsCountSink = len(parsed)
			}
		})
	}

	spanScenarios := []struct {
		name       string
		statements []string
	}{
		{name: "small", statements: buildSpanStatements(10)},
		{name: "medium", statements: buildSpanStatements(50)},
		{name: "large", statements: buildSpanStatements(200)},
	}

	for _, scenario := range spanScenarios {
		b.Run("spans/"+scenario.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				parsed, err := spanParser.ParseStatements(scenario.statements)
				if err != nil {
					b.Fatalf("failed to parse span statements: %v", err)
				}
				parserStatementsCountSink = len(parsed)
			}
		})
	}

	metricScenarios := []struct {
		name       string
		statements []string
	}{
		{name: "small", statements: buildMetricStatements(10)},
		{name: "medium", statements: buildMetricStatements(50)},
		{name: "large", statements: buildMetricStatements(200)},
	}

	for _, scenario := range metricScenarios {
		b.Run("metrics/"+scenario.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				parsed, err := metricParser.ParseStatements(scenario.statements)
				if err != nil {
					b.Fatalf("failed to parse metric statements: %v", err)
				}
				parserStatementsCountSink = len(parsed)
			}
		})
	}
}

func BenchmarkStatementSequenceExecuteLogs(b *testing.B) {
	benchmarkStatementSequenceExecuteLogs(b, ottl.SequenceObserver{})
}

// BenchmarkStatementSequenceExecuteLogsWithObserver measures the overhead of setting a SequenceObserver.
func BenchmarkStatementSequenceExecuteLogsWithObserver(b *testing.B) {
	benchmarkStatementSequenceExecuteLogs(b, noopObserver)
}

func benchmarkStatementSequenceExecuteLogs(b *testing.B, observer ottl.SequenceObserver) {
	settings := componenttest.NewNopTelemetrySettings()
	parser, err := ottllog.NewParser(ottlfuncs.StandardFuncs[*ottllog.TransformContext](), settings, ottllog.EnablePathContextNames())
	if err != nil {
		b.Fatalf("failed to create log parser: %v", err)
	}

	scenarios := []struct {
		name       string
		statements []string
	}{
		{name: "small", statements: buildLogStatements(10)},
		{name: "medium", statements: buildLogStatements(50)},
		{name: "large", statements: buildLogStatements(200)},
	}

	ctx := b.Context()

	for _, scenario := range scenarios {
		parsed, err := parser.ParseStatements(scenario.statements)
		if err != nil {
			b.Fatalf("failed to parse log statements: %v", err)
		}
		sequence := ottllog.NewStatementSequence(parsed, settings, ottllog.StatementSequenceOption(ottl.WithStatementSequenceObserver[*ottllog.TransformContext](observer)))

		contexts := make([]*ottllog.TransformContext, benchmarkContextPoolSize)
		for i := range contexts {
			contexts[i] = newBenchmarkLogContext(len(scenario.statements))
		}

		b.Run(scenario.name, func(b *testing.B) {
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; b.Loop(); i++ {
				if err := sequence.Execute(ctx, contexts[i%len(contexts)]); err != nil {
					b.Fatalf("failed to execute log statements: %v", err)
				}
			}
		})

		for i := range contexts {
			contexts[i].Close()
		}
	}
}

func BenchmarkStatementSequenceExecuteSpans(b *testing.B) {
	benchmarkStatementSequenceExecuteSpans(b, ottl.SequenceObserver{})
}

// BenchmarkStatementSequenceExecuteSpansWithObserver measures the overhead of setting a SequenceObserver.
func BenchmarkStatementSequenceExecuteSpansWithObserver(b *testing.B) {
	benchmarkStatementSequenceExecuteSpans(b, noopObserver)
}

func benchmarkStatementSequenceExecuteSpans(b *testing.B, observer ottl.SequenceObserver) {
	settings := componenttest.NewNopTelemetrySettings()
	parser, err := ottlspan.NewParser(ottlfuncs.StandardFuncs[*ottlspan.TransformContext](), settings, ottlspan.EnablePathContextNames())
	if err != nil {
		b.Fatalf("failed to create span parser: %v", err)
	}

	scenarios := []struct {
		name       string
		statements []string
	}{
		{name: "small", statements: buildSpanStatements(10)},
		{name: "medium", statements: buildSpanStatements(50)},
		{name: "large", statements: buildSpanStatements(200)},
	}

	ctx := b.Context()

	for _, scenario := range scenarios {
		parsed, err := parser.ParseStatements(scenario.statements)
		if err != nil {
			b.Fatalf("failed to parse span statements: %v", err)
		}
		sequence := ottlspan.NewStatementSequence(parsed, settings, ottlspan.StatementSequenceOption(ottl.WithStatementSequenceObserver[*ottlspan.TransformContext](observer)))

		contexts := make([]*ottlspan.TransformContext, benchmarkContextPoolSize)
		for i := range contexts {
			contexts[i] = newBenchmarkSpanContext(len(scenario.statements))
		}

		b.Run(scenario.name, func(b *testing.B) {
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; b.Loop(); i++ {
				if err := sequence.Execute(ctx, contexts[i%len(contexts)]); err != nil {
					b.Fatalf("failed to execute span statements: %v", err)
				}
			}
		})
		for i := range contexts {
			contexts[i].Close()
		}
	}
}

func BenchmarkStatementSequenceExecuteMetrics(b *testing.B) {
	benchmarkStatementSequenceExecuteMetrics(b, ottl.SequenceObserver{})
}

// BenchmarkStatementSequenceExecuteMetricsWithObserver measures the overhead of setting a SequenceObserver.
func BenchmarkStatementSequenceExecuteMetricsWithObserver(b *testing.B) {
	benchmarkStatementSequenceExecuteMetrics(b, noopObserver)
}

func benchmarkStatementSequenceExecuteMetrics(b *testing.B, observer ottl.SequenceObserver) {
	settings := componenttest.NewNopTelemetrySettings()
	parser, err := ottlmetric.NewParser(ottlfuncs.StandardFuncs[*ottlmetric.TransformContext](), settings, ottlmetric.EnablePathContextNames())
	if err != nil {
		b.Fatalf("failed to create metric parser: %v", err)
	}

	scenarios := []struct {
		name       string
		statements []string
	}{
		{name: "small", statements: buildMetricStatements(10)},
		{name: "medium", statements: buildMetricStatements(50)},
		{name: "large", statements: buildMetricStatements(200)},
	}

	ctx := b.Context()

	for _, scenario := range scenarios {
		parsed, err := parser.ParseStatements(scenario.statements)
		if err != nil {
			b.Fatalf("failed to parse metric statements: %v", err)
		}
		sequence := ottlmetric.NewStatementSequence(parsed, settings, ottlmetric.StatementSequenceOption(ottl.WithStatementSequenceObserver[*ottlmetric.TransformContext](observer)))

		contexts := make([]*ottlmetric.TransformContext, benchmarkContextPoolSize)
		for i := range contexts {
			contexts[i] = newBenchmarkMetricContext(len(scenario.statements))
		}

		b.Run(scenario.name, func(b *testing.B) {
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; b.Loop(); i++ {
				if err := sequence.Execute(ctx, contexts[i%len(contexts)]); err != nil {
					b.Fatalf("failed to execute metric statements: %v", err)
				}
			}
		})

		for i := range contexts {
			contexts[i].Close()
		}
	}
}

func BenchmarkConditionSequenceEvalLogs(b *testing.B) {
	benchmarkConditionSequenceEvalLogs(b, ottl.SequenceObserver{})
}

// BenchmarkConditionSequenceEvalLogsWithObserver measures the overhead of setting a SequenceObserver.
func BenchmarkConditionSequenceEvalLogsWithObserver(b *testing.B) {
	benchmarkConditionSequenceEvalLogs(b, noopObserver)
}

func benchmarkConditionSequenceEvalLogs(b *testing.B, observer ottl.SequenceObserver) {
	settings := componenttest.NewNopTelemetrySettings()
	parser, err := ottllog.NewParser(ottlfuncs.StandardFuncs[*ottllog.TransformContext](), settings, ottllog.EnablePathContextNames())
	if err != nil {
		b.Fatalf("failed to create log parser: %v", err)
	}

	conditions := []struct {
		name       string
		predicates []string
	}{
		{name: "small", predicates: buildLogConditions(10)},
		{name: "medium", predicates: buildLogConditions(50)},
		{name: "large", predicates: buildLogConditions(200)},
	}

	ctx := b.Context()

	for _, scenario := range conditions {
		parsed, err := parser.ParseConditions(scenario.predicates)
		if err != nil {
			b.Fatalf("failed to parse log conditions: %v", err)
		}
		sequence := ottllog.NewConditionSequence(parsed, settings, ottllog.ConditionSequenceOption(ottl.WithConditionSequenceObserver[*ottllog.TransformContext](observer)))

		contexts := make([]*ottllog.TransformContext, benchmarkContextPoolSize)
		for i := range contexts {
			contexts[i] = newBenchmarkLogContext(len(scenario.predicates))
		}

		b.Run(scenario.name, func(b *testing.B) {
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; b.Loop(); i++ {
				result, err := sequence.Eval(ctx, contexts[i%len(contexts)])
				if err != nil {
					b.Fatalf("failed to evaluate log conditions: %v", err)
				}
				conditionSequenceResult = result
			}
		})
		for i := range contexts {
			contexts[i].Close()
		}
	}
}

func BenchmarkConditionSequenceEvalMetrics(b *testing.B) {
	benchmarkConditionSequenceEvalMetrics(b, ottl.SequenceObserver{})
}

// BenchmarkConditionSequenceEvalMetricsWithObserver measures the overhead of setting a SequenceObserver.
func BenchmarkConditionSequenceEvalMetricsWithObserver(b *testing.B) {
	benchmarkConditionSequenceEvalMetrics(b, noopObserver)
}

func benchmarkConditionSequenceEvalMetrics(b *testing.B, observer ottl.SequenceObserver) {
	settings := componenttest.NewNopTelemetrySettings()
	parser, err := ottlmetric.NewParser(ottlfuncs.StandardFuncs[*ottlmetric.TransformContext](), settings, ottlmetric.EnablePathContextNames())
	if err != nil {
		b.Fatalf("failed to create metric parser: %v", err)
	}

	conditions := []struct {
		name       string
		predicates []string
	}{
		{name: "small", predicates: buildMetricConditions(10)},
		{name: "medium", predicates: buildMetricConditions(50)},
		{name: "large", predicates: buildMetricConditions(200)},
	}

	ctx := b.Context()

	for _, scenario := range conditions {
		parsed, err := parser.ParseConditions(scenario.predicates)
		if err != nil {
			b.Fatalf("failed to parse metric conditions: %v", err)
		}
		sequence := ottlmetric.NewConditionSequence(parsed, settings, ottlmetric.ConditionSequenceOption(ottl.WithConditionSequenceObserver[*ottlmetric.TransformContext](observer)))

		contexts := make([]*ottlmetric.TransformContext, benchmarkContextPoolSize)
		for i := range contexts {
			contexts[i] = newBenchmarkMetricContext(len(scenario.predicates))
		}

		b.Run(scenario.name, func(b *testing.B) {
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; b.Loop(); i++ {
				result, err := sequence.Eval(ctx, contexts[i%len(contexts)])
				if err != nil {
					b.Fatalf("failed to evaluate metric conditions: %v", err)
				}
				conditionSequenceResult = result
			}
		})
		for i := range contexts {
			contexts[i].Close()
		}
	}
}

func buildMetricStatements(count int) []string {
	result := make([]string, 0, count)
	for i := range count {
		switch i % 5 {
		case 0:
			result = append(result, fmt.Sprintf(`set(metric.metadata["copy_source_%[1]d"], metric.metadata["source_%[1]d"])`, i))
		case 1:
			result = append(result, fmt.Sprintf(`set(metric.metadata["formatted_%[1]d"], Concat([metric.name, metric.unit], "|"))`, i))
		case 2:
			result = append(result, fmt.Sprintf(`set(resource.attributes["metric_env_%[1]d"], resource.attributes["deployment.environment"]) where metric.is_monotonic == true`, i))
		case 3:
			result = append(result, fmt.Sprintf(`set(metric.metadata["normalized_description_%[1]d"], Trim(metric.description))`, i))
		default:
			result = append(result, fmt.Sprintf(`set(metric.metadata["owner_present_%[1]d"], IsString(metric.metadata["owner"]))`, i))
		}
	}
	return result
}

func buildMetricConditions(count int) []string {
	result := make([]string, 0, count)
	for i := range count {
		switch i % 5 {
		case 0:
			result = append(result, "metric.type == METRIC_DATA_TYPE_SUM")
		case 1:
			result = append(result, "metric.aggregation_temporality == AGGREGATION_TEMPORALITY_CUMULATIVE")
		case 2:
			result = append(result, `resource.attributes["deployment.environment"] == "prod"`)
		case 3:
			result = append(result, `metric.metadata["owner"] != nil`)
		default:
			result = append(result, "metric.is_monotonic == true")
		}
	}
	return result
}

func newBenchmarkMetricContext(attributeCount int) *ottlmetric.TransformContext {
	metrics := pmetric.NewMetrics()
	resourceMetrics := metrics.ResourceMetrics().AppendEmpty()
	resource := resourceMetrics.Resource()
	resource.Attributes().PutStr("service.name", "benchmark-service")
	resource.Attributes().PutStr("deployment.environment", "prod")
	resource.Attributes().PutStr("cloud.region", "us-west-2")

	scopeMetrics := resourceMetrics.ScopeMetrics().AppendEmpty()
	scope := scopeMetrics.Scope()
	scope.SetName("benchmark-scope")
	scope.SetVersion("1.0.0")
	scope.Attributes().PutStr("scope_attr", "metrics")

	metric := scopeMetrics.Metrics().AppendEmpty()
	metric.SetName("benchmark-metric")
	metric.SetDescription("total requests processed")
	metric.SetUnit("1")
	metric.Metadata().PutStr("owner", "team-observability")
	metric.Metadata().PutStr("slo", "p95<250ms")
	tags := metric.Metadata().PutEmptySlice("tags")
	tags.AppendEmpty().SetStr("prod")
	tags.AppendEmpty().SetStr("critical")

	sum := metric.SetEmptySum()
	sum.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
	sum.SetIsMonotonic(true)

	dataPoints := sum.DataPoints()
	dp := dataPoints.AppendEmpty()
	dp.SetStartTimestamp(pcommon.Timestamp(1710000000000000000))
	dp.SetTimestamp(pcommon.Timestamp(1710000005000000000))
	dp.Attributes().PutStr("endpoint", "/api")
	dp.Attributes().PutStr("method", "GET")
	dp.SetIntValue(4200)

	for i := range attributeCount {
		metric.Metadata().PutStr(fmt.Sprintf("source_%d", i), fmt.Sprintf("value_%d", i))
		dp.Attributes().PutStr(fmt.Sprintf("label_%d", i), fmt.Sprintf("value_%d", i))
	}

	return ottlmetric.NewTransformContext(resourceMetrics, scopeMetrics, metric)
}

func buildLogStatements(count int) []string {
	result := make([]string, 0, count)
	for i := range count {
		switch i % 5 {
		case 0:
			result = append(result, fmt.Sprintf(`set(log.attributes["conditional_copy_%[1]d"], log.attributes["source_%[1]d"]) where log.attributes["severity_text"] == "error"`, i))
		case 1:
			result = append(result, fmt.Sprintf(`set(log.attributes["sanitized_%[1]d"], ToLowerCase(log.attributes["log_message"]))`, i))
		case 2:
			result = append(result, fmt.Sprintf(`set(log.attributes["length_%[1]d"], Len(log.attributes["source_%[1]d"]))`, i))
		case 3:
			result = append(result, fmt.Sprintf(`set(resource.attributes["resource_copy_%[1]d"], log.attributes["source_%[1]d"]) where resource.attributes["deployment.environment"] == "prod"`, i))
		default:
			result = append(result, fmt.Sprintf(`set(log.attributes["has_critical_%[1]d"], ContainsValue(log.attributes["tags"], "critical"))`, i))
		}
	}
	return result
}

func buildSpanStatements(count int) []string {
	result := make([]string, 0, count)
	for i := range count {
		switch i % 4 {
		case 0:
			result = append(result, fmt.Sprintf(`set(span.attributes["span_copy_%[1]d"], span.attributes["source_%[1]d"]) where span.kind.string == "SPAN_KIND_CLIENT"`, i))
		case 1:
			result = append(result, fmt.Sprintf(`set(span.attributes["status_code_%[1]d"], span.status.code)`, i))
		case 2:
			result = append(result, fmt.Sprintf(`set(resource.attributes["service_name_copy_%[1]d"], resource.attributes["service.name"])`, i))
		default:
			result = append(result, fmt.Sprintf(`set(span.attributes["trace_id_string_%[1]d"], span.trace_id.string)`, i))
		}
	}
	return result
}

func buildLogConditions(count int) []string {
	result := make([]string, 0, count)
	for i := range count {
		switch i % 3 {
		case 0:
			result = append(result, fmt.Sprintf(`log.attributes["source_%[1]d"] != nil`, i))
		case 1:
			result = append(result, `ContainsValue(log.attributes["tags"], "prod")`)
		default:
			result = append(result, `resource.attributes["deployment.environment"] == "prod"`)
		}
	}
	return result
}

func newBenchmarkLogContext(attributeCount int) *ottllog.TransformContext {
	logs := plog.NewLogs()
	resourceLogs := logs.ResourceLogs().AppendEmpty()
	resource := resourceLogs.Resource()
	resource.Attributes().PutStr("service.name", "benchmark-service")
	resource.Attributes().PutStr("deployment.environment", "prod")
	resource.Attributes().PutStr("cloud.region", "us-west-2")
	scopeLogs := resourceLogs.ScopeLogs().AppendEmpty()
	scope := scopeLogs.Scope()
	scope.SetName("benchmark-scope")
	scope.SetVersion("1.0.0")
	scope.Attributes().PutStr("scope_attr", "logs")

	logRecord := scopeLogs.LogRecords().AppendEmpty()
	logRecord.SetTimestamp(pcommon.Timestamp(1710000000000000000))
	logRecord.SetObservedTimestamp(pcommon.Timestamp(1710000000000000000))
	logRecord.Attributes().PutStr("log_message", "user=alice password=secret region=us-west-2")
	logRecord.Attributes().PutStr("severity_text", "error")
	tags := logRecord.Attributes().PutEmptySlice("tags")
	tags.AppendEmpty().SetStr("prod")
	tags.AppendEmpty().SetStr("critical")

	for i := range attributeCount {
		logRecord.Attributes().PutStr(fmt.Sprintf("source_%d", i), fmt.Sprintf("value_%d", i))
	}

	logRecord.Body().SetStr("benchmark log record")

	return ottllog.NewTransformContext(resourceLogs, scopeLogs, logRecord)
}

func newBenchmarkSpanContext(attributeCount int) *ottlspan.TransformContext {
	traces := ptrace.NewTraces()
	resourceSpans := traces.ResourceSpans().AppendEmpty()
	resource := resourceSpans.Resource()
	resource.Attributes().PutStr("service.name", "benchmark-service")
	resource.Attributes().PutStr("deployment.environment", "prod")
	resource.Attributes().PutStr("cloud.region", "us-west-2")
	scopeSpans := resourceSpans.ScopeSpans().AppendEmpty()
	scope := scopeSpans.Scope()
	scope.SetName("benchmark-scope")
	scope.SetVersion("1.0.0")
	scope.Attributes().PutStr("scope_attr", "spans")

	span := scopeSpans.Spans().AppendEmpty()
	span.SetName("benchmark-span")
	span.SetKind(ptrace.SpanKindClient)
	span.SetTraceID(pcommon.TraceID{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15})
	span.SetSpanID(pcommon.SpanID{1, 2, 3, 4, 5, 6, 7, 8})
	span.SetStartTimestamp(pcommon.Timestamp(1710000000000000000))
	span.SetEndTimestamp(pcommon.Timestamp(1710000005000000000))
	span.Status().SetCode(ptrace.StatusCodeOk)
	span.Status().SetMessage("ok")

	for i := range attributeCount {
		span.Attributes().PutStr(fmt.Sprintf("source_%d", i), fmt.Sprintf("span_value_%d", i))
	}

	return ottlspan.NewTransformContext(resourceSpans, scopeSpans, span)
}

func BenchmarkSliceToMap(b *testing.B) {
	settings := componenttest.NewNopTelemetrySettings()
	parser, err := ottllog.NewParser(ottlfuncs.StandardFuncs[*ottllog.TransformContext](), settings, ottllog.EnablePathContextNames())
	if err != nil {
		b.Fatalf("failed to create log parser: %v", err)
	}

	stmtsNoPaths := []string{
		`set(log.attributes["mapped_no_paths"], SliceToMap(log.attributes["arr"]))`,
	}
	stmtsKeyOnly := []string{
		`set(log.attributes["mapped_key_only"], SliceToMap(log.attributes["arr"], ["id"]))`,
	}
	stmtsKeyAndValue := []string{
		`set(log.attributes["mapped_key_value"], SliceToMap(log.attributes["arr"], ["id"], ["nested","k"]))`,
	}

	parsedNoPaths, err := parser.ParseStatements(stmtsNoPaths)
	if err != nil {
		b.Fatalf("failed to parse SliceToMap no-paths statements: %v", err)
	}
	seqNoPaths := ottllog.NewStatementSequence(parsedNoPaths, settings)

	parsedKeyOnly, err := parser.ParseStatements(stmtsKeyOnly)
	if err != nil {
		b.Fatalf("failed to parse SliceToMap key-only statements: %v", err)
	}
	seqKeyOnly := ottllog.NewStatementSequence(parsedKeyOnly, settings)

	parsedKeyAndValue, err := parser.ParseStatements(stmtsKeyAndValue)
	if err != nil {
		b.Fatalf("failed to parse SliceToMap key+value statements: %v", err)
	}
	seqKeyAndValue := ottllog.NewStatementSequence(parsedKeyAndValue, settings)

	sizes := []struct {
		label string
		n     int
	}{
		{"small", 50},
		{"medium", 200},
	}

	for _, sz := range sizes {
		// no_paths: arr is slice of primitives
		b.Run("SliceToMap/no_paths/"+sz.label, func(b *testing.B) {
			ctx := b.Context()
			tc := newSliceContextWithPrimitiveArr(sz.n)

			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				if err := seqNoPaths.Execute(ctx, tc); err != nil {
					b.Fatalf("execute failed: %v", err)
				}
			}
			tc.Close()
		})

		// key_only: arr is slice of maps
		b.Run("SliceToMap/key_only/"+sz.label, func(b *testing.B) {
			ctx := b.Context()
			tc := newSliceContextWithMapArr(sz.n)

			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				if err := seqKeyOnly.Execute(ctx, tc); err != nil {
					b.Fatalf("execute failed: %v", err)
				}
			}
			tc.Close()
		})

		// key_and_value: arr is slice of maps
		b.Run("SliceToMap/key_and_value/"+sz.label, func(b *testing.B) {
			ctx := b.Context()
			tc := newSliceContextWithMapArr(sz.n)

			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				if err := seqKeyAndValue.Execute(ctx, tc); err != nil {
					b.Fatalf("execute failed: %v", err)
				}
			}
			tc.Close()
		})
	}
}

func newSliceContextWithPrimitiveArr(arrSize int) *ottllog.TransformContext {
	logs := plog.NewLogs()
	rl := logs.ResourceLogs().AppendEmpty()
	sl := rl.ScopeLogs().AppendEmpty()
	lr := sl.LogRecords().AppendEmpty()

	lr.SetTimestamp(pcommon.Timestamp(1710000000000000000))
	lr.SetObservedTimestamp(pcommon.Timestamp(1710000000000000000))

	arr := lr.Attributes().PutEmptySlice("arr")
	arr.EnsureCapacity(arrSize)
	for i := range arrSize {
		arr.AppendEmpty().SetStr("v_" + strconv.Itoa(i))
	}

	return ottllog.NewTransformContext(rl, sl, lr)
}

func newSliceContextWithMapArr(arrSize int) *ottllog.TransformContext {
	logs := plog.NewLogs()
	rl := logs.ResourceLogs().AppendEmpty()
	sl := rl.ScopeLogs().AppendEmpty()
	lr := sl.LogRecords().AppendEmpty()

	lr.SetTimestamp(pcommon.Timestamp(1710000000000000000))
	lr.SetObservedTimestamp(pcommon.Timestamp(1710000000000000000))

	arr := lr.Attributes().PutEmptySlice("arr")
	arr.EnsureCapacity(arrSize)
	for i := range arrSize {
		elem := arr.AppendEmpty()
		m := elem.SetEmptyMap()
		m.PutStr("id", "item_"+strconv.Itoa(i))
		m.PutInt("val", int64(i))
		nm := m.PutEmptyMap("nested")
		nm.PutStr("k", "v_"+strconv.Itoa(i))
	}

	return ottllog.NewTransformContext(rl, sl, lr)
}

func BenchmarkLiterals(b *testing.B) {
	settings := componenttest.NewNopTelemetrySettings()
	parser, err := ottllog.NewParser(ottlfuncs.StandardFuncs[*ottllog.TransformContext](), settings, ottllog.EnablePathContextNames())
	if err != nil {
		b.Fatalf("failed to create log parser: %v", err)
	}

	scenarios := []struct {
		name      string
		statement string
	}{
		{"map", `set(log.attributes["literal"], {"tags": log.attributes["tags"], "env": resource.attributes["deployment.environment"], "k": "v"})`},
		{"nested_map", `set(log.attributes["literal"], {"a": {"b": {"tags": log.attributes["tags"], "k": "v"}, "k": "v"}, "k": "v"})`},
		{"list", `set(log.attributes["literal"], [log.attributes["tags"], resource.attributes["deployment.environment"], "v"])`},
		{"list_of_maps", `set(log.attributes["literal"], [{"tags": log.attributes["tags"]}, {"env": resource.attributes["deployment.environment"]}, "v"])`},
	}

	for _, scenario := range scenarios {
		parsed, err := parser.ParseStatements([]string{scenario.statement})
		if err != nil {
			b.Fatalf("failed to parse statement: %v", err)
		}
		sequence := ottllog.NewStatementSequence(parsed, settings)

		b.Run(scenario.name, func(b *testing.B) {
			ctx := b.Context()
			tCtx := newBenchmarkLogContext(0)

			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				if err := sequence.Execute(ctx, tCtx); err != nil {
					b.Fatalf("execute failed: %v", err)
				}
			}
			tCtx.Close()
		})
	}
}

func BenchmarkStringifyAll(b *testing.B) {
	settings := componenttest.NewNopTelemetrySettings()
	parser, err := ottllog.NewParser(ottlfuncs.StandardFuncs[*ottllog.TransformContext](), settings, ottllog.EnablePathContextNames())
	if err != nil {
		b.Fatalf("failed to create log parser: %v", err)
	}

	stmt := `stringify_all(log.attributes)`
	parsed, err := parser.ParseStatements([]string{stmt})
	if err != nil {
		b.Fatalf("failed to parse statement: %v", err)
	}
	sequence := ottllog.NewStatementSequence(parsed, settings)

	scenarios := []struct {
		name     string
		template pcommon.Map
	}{
		{"all_strings_20", newAllStringsMap(20)},
		{"mixed_types_20", newMixedTypesMap(20)},
		{"mixed_types_50", newMixedTypesMap(50)},
	}

	for _, scenario := range scenarios {
		b.Run(scenario.name, func(b *testing.B) {
			ctx := b.Context()
			logs := plog.NewLogs()
			rl := logs.ResourceLogs().AppendEmpty()
			rl.Resource().Attributes().PutStr("service.name", "bench")
			sl := rl.ScopeLogs().AppendEmpty()
			lr := sl.LogRecords().AppendEmpty()
			lr.Body().SetStr("benchmark")
			scenario.template.CopyTo(lr.Attributes())
			tCtx := ottllog.NewTransformContext(rl, sl, lr)

			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				scenario.template.CopyTo(lr.Attributes())
				if err := sequence.Execute(ctx, tCtx); err != nil {
					b.Fatalf("execute failed: %v", err)
				}
			}
			tCtx.Close()
		})
	}
}

func newAllStringsMap(n int) pcommon.Map {
	m := pcommon.NewMap()
	m.EnsureCapacity(n)
	for i := range n {
		m.PutStr(fmt.Sprintf("key_%d", i), fmt.Sprintf("value_%d", i))
	}
	return m
}

func newMixedTypesMap(n int) pcommon.Map {
	m := pcommon.NewMap()
	m.EnsureCapacity(n)

	// Distribution: 40% string, 25% int, 15% bool, 10% map, 10% slice
	strCount := n * 40 / 100
	intCount := n * 25 / 100
	boolCount := n * 15 / 100
	mapCount := n * 10 / 100
	sliceCount := n - strCount - intCount - boolCount - mapCount

	for i := range strCount {
		m.PutStr(fmt.Sprintf("str_%d", i), fmt.Sprintf("value_%d", i))
	}
	for i := range intCount {
		m.PutInt(fmt.Sprintf("int_%d", i), int64(i*100))
	}
	for i := range boolCount {
		m.PutBool(fmt.Sprintf("bool_%d", i), i%2 == 0)
	}
	for i := range mapCount {
		nested := m.PutEmptyMap(fmt.Sprintf("map_%d", i))
		nested.PutStr("k1", "v1")
		nested.PutInt("k2", int64(i))
		nested.PutStr("k3", "v3")
	}
	for i := range sliceCount {
		s := m.PutEmptySlice(fmt.Sprintf("slice_%d", i))
		s.AppendEmpty().SetStr("a")
		s.AppendEmpty().SetInt(int64(i))
		s.AppendEmpty().SetStr("c")
	}
	return m
}

// Recommended CLI invocation:
//
//	go test -run '^$' -bench '^BenchmarkDataPointPMapAccess$' -benchtime 500ms -count 6 -cpu 2 -timeout 999m -benchmem | tee bench.txt
func BenchmarkDataPointPMapAccess(b *testing.B) {
	settings := componenttest.NewNopTelemetrySettings()
	parser, err := ottldatapoint.NewParser(ottlfuncs.StandardFuncs[*ottldatapoint.TransformContext](), settings, ottldatapoint.EnablePathContextNames())
	if err != nil {
		b.Fatalf("failed to create datapoint parser: %v", err)
	}

	statements := []string{
		`delete_key(datapoint.attributes, "missing_key")`,
		`keep_matching_keys(datapoint.attributes, ".*")`,
		`replace_all_patterns(datapoint.attributes, "value", "^nonexistent_", "")`,
		`merge_maps(datapoint.attributes, resource.attributes, "update")`,
	}
	parsed, err := parser.ParseStatements(statements)
	if err != nil {
		b.Fatalf("failed to parse datapoint statements: %v", err)
	}
	sequence := ottldatapoint.NewStatementSequence(parsed, settings)

	metrics := pmetric.NewMetrics()
	rm := metrics.ResourceMetrics().AppendEmpty()
	rm.Resource().Attributes().PutStr("service.name", "benchmark-service")
	sm := rm.ScopeMetrics().AppendEmpty()
	metric := sm.Metrics().AppendEmpty()
	dp := metric.SetEmptySum().DataPoints().AppendEmpty()
	dp.Attributes().PutStr("service.name", "old-service")
	for i := range 10 {
		dp.Attributes().PutStr(fmt.Sprintf("label_%d", i), fmt.Sprintf("value_%d", i))
	}

	tCtx := ottldatapoint.NewTransformContext(rm, sm, metric, dp)
	b.Cleanup(tCtx.Close)

	ctx := b.Context()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if err := sequence.Execute(ctx, tCtx); err != nil {
			b.Fatalf("failed to execute datapoint statements: %v", err)
		}
	}
}

// Recommended CLI invocation:
//
//	go test -run '^$' -bench '^BenchmarkDataPointPMapInsertAndReplaceKey$' -benchtime 500ms -count 6 -cpu 2 -timeout 999m -benchmem | tee bench.txt
func BenchmarkDataPointPMapInsertAndReplaceKey(b *testing.B) {
	settings := componenttest.NewNopTelemetrySettings()
	parser, err := ottldatapoint.NewParser(ottlfuncs.StandardFuncs[*ottldatapoint.TransformContext](), settings, ottldatapoint.EnablePathContextNames())
	if err != nil {
		b.Fatalf("failed to create datapoint parser: %v", err)
	}

	statements := []string{
		`replace_all_patterns(datapoint.attributes, "key", "^nonexistent_", "")`,
		`set(datapoint.attributes["exported_job"], datapoint.attributes["label_0"])`,
		`delete_key(datapoint.attributes, "exported_job")`,
		`merge_maps(datapoint.attributes, resource.attributes, "insert")`,
		`delete_key(datapoint.attributes, "service.name")`,
	}
	parsed, err := parser.ParseStatements(statements)
	if err != nil {
		b.Fatalf("failed to parse datapoint statements: %v", err)
	}
	sequence := ottldatapoint.NewStatementSequence(parsed, settings)

	for _, attrCount := range []int{10, 50} {
		b.Run(fmt.Sprintf("attrs=%d", attrCount), func(b *testing.B) {
			metrics := pmetric.NewMetrics()
			rm := metrics.ResourceMetrics().AppendEmpty()
			rm.Resource().Attributes().PutStr("service.name", "benchmark-service")
			sm := rm.ScopeMetrics().AppendEmpty()
			metric := sm.Metrics().AppendEmpty()
			dp := metric.SetEmptySum().DataPoints().AppendEmpty()
			dp.Attributes().EnsureCapacity(attrCount + 2)
			for i := range attrCount {
				dp.Attributes().PutStr(fmt.Sprintf("label_%d", i), fmt.Sprintf("value_%d", i))
			}

			tCtx := ottldatapoint.NewTransformContext(rm, sm, metric, dp)
			b.Cleanup(tCtx.Close)

			ctx := b.Context()
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				if err := sequence.Execute(ctx, tCtx); err != nil {
					b.Fatalf("failed to execute datapoint statements: %v", err)
				}
			}
		})
	}
}
