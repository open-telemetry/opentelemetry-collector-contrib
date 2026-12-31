// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package traces // import "github.com/open-telemetry/opentelemetry-collector-contrib/processor/transformprocessor/internal/traces"

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/Masterminds/semver/v3"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/otel/attribute"
	conventions "go.opentelemetry.io/otel/semconv/v1.45.0"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/contexts/ottlspan"
)

var (
	minKnownSemConvVersion = semver.MustParse("1.37.0")
	maxKnownSemConvVersion = semver.MustParse("1.45.0")
	// Semconv 1.39.0 made rpc.method fully-qualified and introduced the `{rpc.system.name}` span name when rpc.method is missing or `_OTHER`.
	rpcFullyQualifiedMethodSemConvVersion = semver.MustParse("1.39.0")
	// Semconv 1.45.0 renamed `messaging.system` to `messaging.system.name`.
	messagingSystemNameSemConvVersion = semver.MustParse("1.45.0")
)

const otherValue = "_OTHER"

type setSemconvSpanNameArguments struct {
	SemconvVersion            string
	OriginalSpanNameAttribute ottl.Optional[string]
}

func NewSetSemconvSpanNameFactory() ottl.Factory[*ottlspan.TransformContext] {
	return ottl.NewFactory("set_semconv_span_name", &setSemconvSpanNameArguments{}, createSetSemconvSpanNameFunction)
}

func createSetSemconvSpanNameFunction(_ ottl.FunctionContext, oArgs ottl.Arguments) (ottl.ExprFunc[*ottlspan.TransformContext], error) {
	args, semconvVersion, err := parseSemconvSpanNameArguments(oArgs)
	if err != nil {
		return nil, err
	}
	return func(_ context.Context, tCtx *ottlspan.TransformContext) (any, error) {
		setSemconvSpanName(semconvVersion, args.OriginalSpanNameAttribute, tCtx.GetSpan())
		return nil, nil
	}, nil
}

func parseSemconvSpanNameArguments(oArgs ottl.Arguments) (*setSemconvSpanNameArguments, *semver.Version, error) {
	args, ok := oArgs.(*setSemconvSpanNameArguments)
	if !ok {
		return nil, nil, errors.New("NewSetSemconvSpanNameFactory args must be of type *setSemconvSpanNameArguments")
	}
	semconvVersion, err := semver.NewVersion(args.SemconvVersion)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to parse semconv version %q: %w", args.SemconvVersion, err)
	}
	if semconvVersion.LessThan(minKnownSemConvVersion) || semconvVersion.GreaterThan(maxKnownSemConvVersion) {
		return nil, nil, fmt.Errorf("unsupported semconv version %q: must be between %s and %s", args.SemconvVersion, minKnownSemConvVersion, maxKnownSemConvVersion)
	}
	if !args.OriginalSpanNameAttribute.IsEmpty() && args.OriginalSpanNameAttribute.Get() == "" {
		return nil, nil, errors.New("originalSpanNameAttribute cannot be an empty string")
	}
	return args, semconvVersion, nil
}

func setSemconvSpanName(semconvVersion *semver.Version, originalSpanNameAttribute ottl.Optional[string], span ptrace.Span) {
	originalSpanName := span.Name()
	semConvSpanName := deriveSemconvSpanName(semconvVersion, span)
	span.SetName(semConvSpanName)
	if originalSpanName != semConvSpanName && !originalSpanNameAttribute.IsEmpty() {
		span.Attributes().PutStr(originalSpanNameAttribute.Get(), originalSpanName)
	}
}

func deriveSemconvSpanName(semconvVersion *semver.Version, span ptrace.Span) string {
	switch span.Kind() {
	case ptrace.SpanKindServer:
		spanName := httpSpanName(span, conventions.HTTPRouteKey)
		if spanName != "" {
			return spanName
		}
		spanName = rpcSpanName(semconvVersion, span)
		if spanName != "" {
			return spanName
		}
		spanName = messagingSpanName(semconvVersion, span)
		if spanName != "" {
			return spanName
		}
	case ptrace.SpanKindConsumer:
		spanName := messagingSpanName(semconvVersion, span)
		if spanName != "" {
			return spanName
		}
	case ptrace.SpanKindClient:
		spanName := httpSpanName(span, conventions.URLTemplateKey)
		if spanName != "" {
			return spanName
		}
		spanName = rpcSpanName(semconvVersion, span)
		if spanName != "" {
			return spanName
		}
		spanName = dbSpanName(span)
		if spanName != "" {
			return spanName
		}
		spanName = messagingSpanName(semconvVersion, span)
		if spanName != "" {
			return spanName
		}
	case ptrace.SpanKindProducer:
		spanName := messagingSpanName(semconvVersion, span)
		if spanName != "" {
			return spanName
		}
	case ptrace.SpanKindUnspecified, ptrace.SpanKindInternal:
	}
	// If no semantic convention defines the span name, default to the original span name
	return span.Name()
}

// https://opentelemetry.io/docs/specs/semconv/http/http-spans/
func httpSpanName(span ptrace.Span, subject attribute.Key) string {
	if method, ok := attributeValue(span, conventions.HTTPRequestMethodKey, "http.method"); ok {
		methodName := method.AsString()
		if methodName == otherValue {
			methodName = "HTTP"
		}
		if subjectVal, ok := span.Attributes().Get(string(subject)); ok {
			return methodName + " " + subjectVal.AsString()
		}
		return methodName
	}
	return ""
}

// https://opentelemetry.io/docs/specs/semconv/rpc/rpc-spans/
func rpcSpanName(semconvVersion *semver.Version, span ptrace.Span) string {
	if system, ok := attributeValue(span, conventions.RPCSystemNameKey, "rpc.system"); ok {
		method, okMethod := attributeValue(span, conventions.RPCMethodKey, "rpc.grpc.method")
		service, okService := attributeValue(span, "rpc.service", "rpc.grpc.service")

		if !semconvVersion.LessThan(rpcFullyQualifiedMethodSemConvVersion) {
			if !okMethod || method.AsString() == otherValue {
				return system.AsString()
			}
			// Deprecated instrumentation may still send a short method alongside the service.
			if okService && !strings.Contains(method.AsString(), "/") {
				return service.AsString() + "/" + method.AsString()
			}
			return method.AsString()
		}

		if okMethod && okService {
			return service.AsString() + "/" + method.AsString()
		}
		if okMethod {
			return method.AsString()
		}
		if okService {
			return service.AsString() + "/*"
		}
		return system.AsString()
	}
	return ""
}

// https://opentelemetry.io/docs/specs/semconv/database/database-spans/
func dbSpanName(span ptrace.Span) string {
	if system, ok := attributeValue(span, conventions.DBSystemNameKey, "db.system"); ok {
		if summary, ok := span.Attributes().Get(string(conventions.DBQuerySummaryKey)); ok {
			return summary.AsString()
		}
		operationName := ""
		if operation, ok := attributeValue(span, conventions.DBOperationNameKey, "db.operation"); ok {
			operationName = operation.AsString()
		}

		target := databaseTarget(span, system.AsString())

		if operationName != "" && target != "" {
			return operationName + " " + target
		}
		if operationName != "" {
			return operationName
		}
		if target != "" {
			return target
		}
		return system.AsString()
	}
	return ""
}

func databaseTarget(span ptrace.Span, dbSystem string) string {
	dbNamespace := ""
	// https://opentelemetry.io/docs/specs/semconv/db/redis/
	// db.namespace SHOULD NOT be used in Redis span names since it is a numeric database index.
	if dbSystem != conventions.DBSystemNameRedis.Value.AsString() {
		if namespace, ok := attributeValue(span, conventions.DBNamespaceKey, "db.name"); ok {
			dbNamespace = namespace.AsString()
		}
	}

	if collection, ok := span.Attributes().Get(string(conventions.DBCollectionNameKey)); ok {
		if dbNamespace != "" {
			return dbNamespace + "." + collection.AsString()
		}
		return collection.AsString()
	}

	if storedProcedure, ok := span.Attributes().Get(string(conventions.DBStoredProcedureNameKey)); ok {
		if dbNamespace != "" {
			return dbNamespace + "." + storedProcedure.AsString()
		}
		return storedProcedure.AsString()
	}

	if dbNamespace != "" {
		return dbNamespace
	}

	if serverAddress, ok := span.Attributes().Get(string(conventions.ServerAddressKey)); ok {
		if serverPort, ok := span.Attributes().Get(string(conventions.ServerPortKey)); ok {
			return serverAddress.AsString() + ":" + serverPort.AsString()
		}
		return serverAddress.AsString()
	}
	return ""
}

// https://opentelemetry.io/docs/specs/semconv/messaging/messaging-spans/#span-name
func messagingSpanName(semconvVersion *semver.Version, span ptrace.Span) string {
	if system, ok := messagingSystem(semconvVersion, span); ok {
		operation, okOperation := attributeValue(span, conventions.MessagingOperationNameKey, "messaging.operation")
		destination := messagingDestination(span)

		if okOperation && destination != "" {
			return operation.AsString() + " " + destination
		}
		if destination != "" {
			return destination
		}
		if okOperation {
			return operation.AsString()
		}
		return system.AsString()
	}
	return ""
}

// messagingSystem returns the messaging system attribute defined by the given semconv version.
// Before 1.45.0, only `messaging.system` is read to preserve the existing behavior.
// From 1.45.0, `messaging.system.name` is read, falling back to the deprecated `messaging.system`.
func messagingSystem(semconvVersion *semver.Version, span ptrace.Span) (pcommon.Value, bool) {
	if semconvVersion.LessThan(messagingSystemNameSemConvVersion) {
		return span.Attributes().Get("messaging.system")
	}
	return attributeValue(span, conventions.MessagingSystemNameKey, "messaging.system")
}

// https://opentelemetry.io/docs/specs/semconv/messaging/messaging-spans/#span-name
func messagingDestination(span ptrace.Span) string {
	if temporaryDestination, ok := span.Attributes().Get(string(conventions.MessagingDestinationTemporaryKey)); ok {
		if temporaryDestination.Bool() {
			return "(temporary)"
		}
	}
	if anonymousDestination, ok := span.Attributes().Get(string(conventions.MessagingDestinationAnonymousKey)); ok {
		// anonymous destinations should also be marked as temporary by the messaging instrumentation
		// double check in case the instrumentation forgot to mark the anonymous destination as temporary
		if anonymousDestination.Bool() {
			return "(anonymous)"
		}
	}
	if destinationTemplate, ok := span.Attributes().Get(string(conventions.MessagingDestinationTemplateKey)); ok {
		return destinationTemplate.AsString()
	}
	if destinationName, ok := attributeValue(span, conventions.MessagingDestinationNameKey, "messaging.destination"); ok {
		return destinationName.AsString()
	}
	if serverAddress, ok := span.Attributes().Get(string(conventions.ServerAddressKey)); ok {
		if serverPort, ok := span.Attributes().Get(string(conventions.ServerPortKey)); ok {
			return serverAddress.AsString() + ":" + serverPort.AsString()
		}
		return serverAddress.AsString()
	}
	return ""
}

func attributeValue(span ptrace.Span, name attribute.Key, alias string) (pcommon.Value, bool) {
	if val, ok := span.Attributes().Get(string(name)); ok {
		return val, true
	}
	if alias != "" {
		if val, ok := span.Attributes().Get(alias); ok {
			return val, true
		}
	}
	return pcommon.Value{}, false
}
