// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package openllmetry // import "github.com/open-telemetry/opentelemetry-collector-contrib/processor/genainormalizerprocessor/internal/openllmetry"

import (
	"strings"

	semconvai "github.com/traceloop/go-openllmetry/semconv-ai"
	"go.opentelemetry.io/collector/pdata/pcommon"

	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/genainormalizerprocessor/internal/otelsemconv"
)

// operationNameValues maps OpenLLMetry traceloop.span.kind and llm.request.type
// values to OTel GenAI operation names. Keys are lowercased; Transform
// lowercases the input before lookup.
var operationNameValues = map[string]string{
	// traceloop.span.kind (original: lowercase)
	"workflow": otelsemconv.GenAIOperationNameInvokeWorkflow,
	"agent":    otelsemconv.GenAIOperationNameInvokeAgent,
	"tool":     otelsemconv.GenAIOperationNameExecuteTool,

	// llm.request.type (original: lowercase)
	"completion": otelsemconv.GenAIOperationNameTextCompletion,
	"chat":       otelsemconv.GenAIOperationNameChat,
	"rerank":     otelsemconv.GenAIOperationNameRetrieval,
	"embedding":  otelsemconv.GenAIOperationNameEmbeddings,
}

// Transform applies OpenLLMetry-specific value-level normalization. It folds
// llm.request.type and traceloop.span.kind strings onto the
// gen_ai.operation.name enum (case-insensitive) and copies all other values
// verbatim. Type-level enforcement (e.g. wrapping a string finish_reason
// into the spec's []string at gen_ai.response.finish_reasons) is the
// processor's responsibility via otelsemconv.Coerce.
func Transform(targetKey string, src, dst pcommon.Value) {
	if targetKey == otelsemconv.GenAIOperationName && src.Type() == pcommon.ValueTypeStr {
		if mapped, ok := operationNameValues[strings.ToLower(src.Str())]; ok {
			dst.SetStr(mapped)
			return
		}
	}
	src.CopyTo(dst)
}

// ShouldNormalize avoids reporting non-agent workflow steps as invocations
// and only attaches agent names to real agent or workflow spans.
func ShouldNormalize(sourceKey string, attrs pcommon.Map) bool {
	switch sourceKey {
	case string(semconvai.TraceloopSpanKind), string(semconvai.LLMRequestType):
		value, ok := attrs.Get(sourceKey)
		if !ok || value.Type() != pcommon.ValueTypeStr {
			return false
		}
		_, ok = operationNameValues[strings.ToLower(value.Str())]
		return ok
	case string(semconvai.TraceloopEntityName):
		kind, ok := attrs.Get(string(semconvai.TraceloopSpanKind))
		if !ok || kind.Type() != pcommon.ValueTypeStr {
			return false
		}
		return strings.EqualFold(kind.Str(), "agent") || strings.EqualFold(kind.Str(), "workflow")
	}
	return true
}
