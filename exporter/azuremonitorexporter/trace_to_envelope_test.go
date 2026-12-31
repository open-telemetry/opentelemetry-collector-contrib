// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package azuremonitorexporter

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/microsoft/ApplicationInsights-Go/appinsights/contracts"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/coreinternal/traceutil"
)

const (
	defaultServerAddress = "foo.com"

	defaultRequestDataEnvelopeName          = "Microsoft.ApplicationInsights.Request"
	defaultRemoteDependencyDataEnvelopeName = "Microsoft.ApplicationInsights.RemoteDependency"
	defaultMessageDataEnvelopeName          = "Microsoft.ApplicationInsights.Message"
	defaultExceptionDataEnvelopeName        = "Microsoft.ApplicationInsights.Exception"
	defaultServiceName                      = "foo"
	defaultServiceNamespace                 = "ns1"
	defaultServiceInstance                  = "112345"
	defaultServiceVersion                   = "1.0"
	defaultOSName                           = "Linux"
	defaultOSVersion                        = "1.0"
	defaultDeviceManufacturer               = "Initech"
	defaultDeviceModelIdentifier            = "Machine"
	defaultScopeName                        = "myinstrumentationlib"
	defaultScopeVersion                     = "1.0"
	defaultHTTPMethod                       = http.MethodGet
	defaultHTTPServerPort                   = 80
	defaultURLFull                          = "https://foo/bar/12345?biz=baz"
	defaultHTTPServerSpanName               = "/bar"
	defaultHTTPClientSpanName               = defaultHTTPMethod
	defaultHTTPStatusCode                   = 200
	defaultRPCSystem                        = "grpc"
	defaultRPCSpanName                      = "com.example.ExampleRmiService/exampleMethod"
	defaultRPCStatusCode                    = 0
	defaultDBSystem                         = "mssql"
	defaultDBSpanName                       = "astoredproc"
	defaultDBStatement                      = "exec astoredproc1"
	defaultDBOperation                      = "exec astoredproc2"
	defaultMessagingSpanName                = "MyQueue"
	defaultMessagingSystem                  = "kafka"
	defaultMessagingDestination             = "MyQueue"
	defaultMessagingOperationName           = "ack"
	defaultInternalSpanName                 = "MethodX"
)

var (
	defaultTraceID                = [16]byte{35, 191, 77, 229, 162, 242, 217, 75, 148, 170, 81, 99, 227, 163, 145, 25}
	defaultTraceIDAsHex           = fmt.Sprintf("%02x", defaultTraceID)
	defaultSpanID                 = [8]byte{35, 191, 77, 229, 162, 242, 217, 76}
	defaultSpanIDAsHex            = fmt.Sprintf("%02x", defaultSpanID)
	defaultParentSpanID           = [8]byte{35, 191, 77, 229, 162, 242, 217, 77}
	defaultParentSpanIDAsHex      = fmt.Sprintf("%02x", defaultParentSpanID)
	defaultSpanStartTime          = pcommon.Timestamp(0)
	defaultSpanEndTme             = pcommon.Timestamp(60000000000)
	defaultSpanDuration           = formatDuration(toTime(defaultSpanEndTme).Sub(toTime(defaultSpanStartTime)))
	defaultSpanEventTime          = pcommon.Timestamp(0)
	defaultHTTPStatusCodeAsString = strconv.FormatInt(defaultHTTPStatusCode, 10)
	defaultRPCStatusCodeAsString  = strconv.FormatInt(defaultRPCStatusCode, 10)

	// Same as RPC codes?
	defaultDatabaseStatusCodeAsString  = strconv.FormatInt(defaultRPCStatusCode, 10)
	defaultMessagingStatusCodeAsString = strconv.FormatInt(defaultRPCStatusCode, 10)

	// Required attribute for any HTTP Span
	requiredHTTPAttributes = map[string]any{
		"http.request.method": defaultHTTPMethod,
		"server.address":      defaultServerAddress,
		"server.port":         defaultHTTPServerPort,
		"url.full":            defaultURLFull,
	}

	// Required attribute for any RPC Span
	requiredRPCAttributes = map[string]any{
		"rpc.system":     defaultRPCSystem,
		"server.address": defaultServerAddress,
	}

	requiredDatabaseAttributes = map[string]any{
		"db.system.name": defaultDBSystem,
	}

	requiredMessagingAttributes = map[string]any{
		"messaging.operation.name": defaultMessagingOperationName,
		"messaging.system":         defaultMessagingSystem,
	}

	defaultResource               = getResource()
	defaultInstrumentationLibrary = getScope()
)

/*
	https://github.com/open-telemetry/opentelemetry-specification/blob/main/specification/trace/semantic_conventions/http.md#http-server-semantic-conventions
	We need to test the following attribute sets for HTTP Server Spans:
	http.scheme, http.host, http.target
	http.scheme, http.server_name, net.host.port, http.target
	http.scheme, net.host.name, net.host.port, http.target
	http.url
*/

// Tests proper assignment for a HTTP server span
// http.scheme, http.host, http.target => data.Url
// Also sets a few other things to increase code coverage:
// - a specific SpanStatus as opposed to none
// - an error http.status_code
// - http.route is specified which should replace Span name as part of the RequestData name
// - no http.client_ip or net.peer.ip specified which causes data.Source to be empty
// - adds a few different types of attributes
func TestHTTPServerSpanToRequestDataAttributeSet1(t *testing.T) {
	span := getDefaultHTTPServerSpan()
	span.Status().SetCode(ptrace.StatusCodeError)
	span.Status().SetMessage("Fubar")
	spanAttributes := span.Attributes()

	// http.scheme, http.host, http.target => data.Url
	spanAttributes.PutStr("url.scheme", "https")
	spanAttributes.PutStr("server.address", "foo")
	spanAttributes.PutStr("url.path", "/bar")
	spanAttributes.PutStr("url.query", "biz=baz")

	// Reset server port to null
	spanAttributes.PutStr("server.port", "")

	// A non 2xx status code
	spanAttributes.PutInt("http.response.status_code", 400)

	// A specific http route
	spanAttributes.PutStr("http.route", "bizzle")

	// Unused but should get copied to the RequestData .Properties and .Measurements
	spanAttributes.PutBool("somebool", false)
	spanAttributes.PutDouble("somedouble", 0.1)

	envelopes, _ := spanToEnvelopes(defaultResource, defaultInstrumentationLibrary, span, true, httpStatusCodeSuccessConfig{}, nil, zap.NewNop())
	envelope := envelopes[0]
	commonEnvelopeValidations(t, span, envelope, defaultRequestDataEnvelopeName)
	data := envelope.Data.(*contracts.Data).BaseData.(*contracts.RequestData)

	// set verification
	commonRequestDataValidations(t, span, data)

	assert.Equal(t, "400", data.ResponseCode)
	assert.False(t, data.Success)
	assert.Empty(t, data.Source)
	assert.Equal(t, "GET /bizzle", data.Name)
	assert.Equal(t, "https://foo/bar?biz=baz", data.Url)
	assert.Equal(t, span.Status().Message(), data.Properties[attributeOtelStatusDescription])
}

// Tests proper assignment for a HTTP server span
// http.scheme, http.server_name, net.host.port, http.target
// Also tests:
// - net.peer.ip => data.Source
func TestHTTPServerSpanToRequestDataAttributeSet2(t *testing.T) {
	span := getDefaultHTTPServerSpan()
	spanAttributes := span.Attributes()

	spanAttributes.PutInt("http.response.status_code", defaultHTTPStatusCode)
	spanAttributes.PutStr("url.scheme", "https")
	spanAttributes.PutStr("server.address", "foo")
	spanAttributes.PutInt("server.port", 81)
	spanAttributes.PutStr("url.path", "/bar")
	spanAttributes.PutStr("url.query", "biz=baz")

	spanAttributes.PutStr("network.peer.address", "127.0.0.1")

	envelopes, _ := spanToEnvelopes(defaultResource, defaultInstrumentationLibrary, span, true, httpStatusCodeSuccessConfig{}, nil, zap.NewNop())
	envelope := envelopes[0]
	commonEnvelopeValidations(t, span, envelope, defaultRequestDataEnvelopeName)
	data := envelope.Data.(*contracts.Data).BaseData.(*contracts.RequestData)

	defaultHTTPRequestDataValidations(t, span, data)
	assert.Equal(t, "127.0.0.1", data.Source)
	assert.Equal(t, "https://foo:81/bar?biz=baz", data.Url)
}

// Tests proper assignment for a HTTP server span
// http.scheme, net.host.name, net.host.port, http.target
// Also tests:
// - http.client_ip and net.peer.ip specified => data.Source from http.client_ip
func TestHTTPServerSpanToRequestDataAttributeSet3(t *testing.T) {
	span := getDefaultHTTPServerSpan()
	spanAttributes := span.Attributes()

	spanAttributes.PutInt("http.response.status_code", defaultHTTPStatusCode)
	spanAttributes.PutStr("url.scheme", "https")
	spanAttributes.PutStr("server.address", "foo")
	spanAttributes.PutInt("server.port", 81)
	spanAttributes.PutStr("url.path", "/bar")
	spanAttributes.PutStr("url.query", "biz=baz")

	spanAttributes.PutStr("client.address", "127.0.0.2")
	spanAttributes.PutStr("network.peer.address", "127.0.0.1")

	envelopes, _ := spanToEnvelopes(defaultResource, defaultInstrumentationLibrary, span, true, httpStatusCodeSuccessConfig{}, nil, zap.NewNop())
	envelope := envelopes[0]
	commonEnvelopeValidations(t, span, envelope, defaultRequestDataEnvelopeName)
	data := envelope.Data.(*contracts.Data).BaseData.(*contracts.RequestData)
	defaultHTTPRequestDataValidations(t, span, data)
	assert.Equal(t, "127.0.0.2", data.Source)
	assert.Equal(t, "https://foo:81/bar?biz=baz", data.Url)
}

// Tests proper assignment for a HTTP server span
// http.url
func TestHTTPServerSpanToRequestDataAttributeSet4(t *testing.T) {
	span := getDefaultHTTPServerSpan()
	spanAttributes := span.Attributes()

	spanAttributes.PutInt("http.response.status_code", defaultHTTPStatusCode)
	spanAttributes.PutStr("url.full", "https://foo:81/bar?biz=baz")

	envelopes, _ := spanToEnvelopes(defaultResource, defaultInstrumentationLibrary, span, true, httpStatusCodeSuccessConfig{}, nil, zap.NewNop())
	envelope := envelopes[0]
	commonEnvelopeValidations(t, span, envelope, defaultRequestDataEnvelopeName)
	data := envelope.Data.(*contracts.Data).BaseData.(*contracts.RequestData)
	defaultHTTPRequestDataValidations(t, span, data)
	assert.Equal(t, "https://foo:81/bar?biz=baz", data.Url)
}

/*
	https://github.com/open-telemetry/opentelemetry-specification/blob/main/specification/trace/semantic_conventions/http.md#http-server-semantic-conventions
	We need to test the following attribute sets for HTTP Client Spans:
	http.url
	http.scheme, http.host, http.target
	http.scheme, net.peer.name, net.peer.port, http.target
	http.scheme, net.peer.ip, net.peer.port, http.target
*/

// Tests proper assignment for a HTTP client span
// http.url
// Also tests:
// - a non 2xx http.status_code
func TestHTTPClientSpanToRemoteDependencyAttributeSet1(t *testing.T) {
	span := getDefaultHTTPClientSpan()
	spanAttributes := span.Attributes()

	spanAttributes.PutStr("url.full", "https://foo:81/bar?biz=baz")
	spanAttributes.PutInt("http.response.status_code", 400)

	envelopes, _ := spanToEnvelopes(defaultResource, defaultInstrumentationLibrary, span, true, httpStatusCodeSuccessConfig{}, nil, zap.NewNop())
	envelope := envelopes[0]
	commonEnvelopeValidations(t, span, envelope, defaultRemoteDependencyDataEnvelopeName)
	data := envelope.Data.(*contracts.Data).BaseData.(*contracts.RemoteDependencyData)
	commonRemoteDependencyDataValidations(t, span, data)

	assert.Equal(t, "400", data.ResultCode)
	assert.False(t, data.Success)
	assert.Equal(t, defaultHTTPMethod, data.Name)
	assert.Equal(t, "https://foo:81/bar?biz=baz", data.Data)
	assert.Equal(t, "HTTP", data.Type)
}

// Tests proper assignment for a HTTP client span
// http.scheme, http.host, http.target
// Also tests:
// - a specific http.route is specified => data.Name
func TestHTTPClientSpanToRemoteDependencyAttributeSet2(t *testing.T) {
	span := getDefaultHTTPClientSpan()
	spanAttributes := span.Attributes()

	// http.scheme, http.host, http.target => data.Url
	spanAttributes.PutInt("http.response.status_code", defaultHTTPStatusCode)
	spanAttributes.PutStr("url.scheme", "https")
	spanAttributes.PutStr("client.address", "foo")
	spanAttributes.PutStr("url.path", "/bar/12345")
	spanAttributes.PutStr("url.query", "biz=baz")

	// Removing URL Full Key to test fallback although http client span requires url.full see https://github.com/open-telemetry/semantic-conventions/blob/v1.34.0/docs/http/http-spans.md
	spanAttributes.PutStr("url.full", "")

	// A specific http.route
	spanAttributes.PutStr("http.route", "/bar/:baz_id")

	envelopes, _ := spanToEnvelopes(defaultResource, defaultInstrumentationLibrary, span, true, httpStatusCodeSuccessConfig{}, nil, zap.NewNop())
	envelope := envelopes[0]
	commonEnvelopeValidations(t, span, envelope, defaultRemoteDependencyDataEnvelopeName)
	data := envelope.Data.(*contracts.Data).BaseData.(*contracts.RemoteDependencyData)
	commonRemoteDependencyDataValidations(t, span, data)

	assert.Equal(t, "200", data.ResultCode)
	assert.True(t, data.Success)
	assert.Equal(t, defaultHTTPMethod+" /bar/:baz_id", data.Name)
	assert.Equal(t, "https://foo/bar/12345?biz=baz", data.Data)
	assert.Equal(t, "HTTP", data.Type)
}

// Tests proper assignment for a HTTP client span
// http.scheme, net.peer.name, net.peer.port, http.target
func TestHTTPClientSpanToRemoteDependencyAttributeSet3(t *testing.T) {
	span := getDefaultHTTPClientSpan()
	spanAttributes := span.Attributes()

	spanAttributes.PutInt("http.response.status_code", defaultHTTPStatusCode)
	spanAttributes.PutStr("url.scheme", "https")
	spanAttributes.PutStr("client.address", "foo")
	spanAttributes.PutInt("client.port", 81)
	spanAttributes.PutStr("url.path", "/bar")
	spanAttributes.PutStr("url.query", "biz=baz")

	// Removing URL Full Key to test fallback although http client span requires url.full see https://github.com/open-telemetry/semantic-conventions/blob/v1.34.0/docs/http/http-spans.md
	spanAttributes.PutStr("url.full", "")

	envelopes, _ := spanToEnvelopes(defaultResource, defaultInstrumentationLibrary, span, true, httpStatusCodeSuccessConfig{}, nil, zap.NewNop())
	envelope := envelopes[0]
	commonEnvelopeValidations(t, span, envelope, defaultRemoteDependencyDataEnvelopeName)
	data := envelope.Data.(*contracts.Data).BaseData.(*contracts.RemoteDependencyData)
	defaultHTTPRemoteDependencyDataValidations(t, span, data)
	assert.Equal(t, "https://foo:81/bar?biz=baz", data.Data)
}

// Tests proper assignment for a HTTP client span
// http.scheme, net.peer.ip, net.peer.port, http.target, enduser.id
func TestHTTPClientSpanToRemoteDependencyAttributeSet4(t *testing.T) {
	span := getDefaultHTTPClientSpan()
	spanAttributes := span.Attributes()

	spanAttributes.PutInt("http.response.status_code", defaultHTTPStatusCode)
	spanAttributes.PutStr("url.scheme", "https")
	spanAttributes.PutStr("network.peer.address", "127.0.0.1")
	spanAttributes.PutInt("client.port", 81)
	spanAttributes.PutStr("url.path", "/bar")
	spanAttributes.PutStr("url.query", "biz=baz")
	spanAttributes.PutStr("enduser.id", "12345")

	// Removing URL Full Key to test fallback although http client span requires url.full see https://github.com/open-telemetry/semantic-conventions/blob/v1.34.0/docs/http/http-spans.md
	spanAttributes.PutStr("url.full", "")

	envelopes, _ := spanToEnvelopes(defaultResource, defaultInstrumentationLibrary, span, true, httpStatusCodeSuccessConfig{}, nil, zap.NewNop())
	envelope := envelopes[0]
	commonEnvelopeValidations(t, span, envelope, defaultRemoteDependencyDataEnvelopeName)
	data := envelope.Data.(*contracts.Data).BaseData.(*contracts.RemoteDependencyData)
	defaultHTTPRemoteDependencyDataValidations(t, span, data)
	assert.Equal(t, "https://127.0.0.1:81/bar?biz=baz", data.Data)
	assert.Equal(t, "12345", envelope.Tags[contracts.UserId])
}

func TestHTTPStatusSuccessConfig(t *testing.T) {
	tests := []struct {
		name              string
		span              ptrace.Span
		httpSuccessConfig httpStatusCodeSuccessConfig
		wantSuccess       bool
	}{
		{
			name:        "default server 404 remains failure",
			span:        getHTTPSpanWithStatusCode(ptrace.SpanKindServer, http.StatusNotFound),
			wantSuccess: false,
		},
		{
			name:        "default client 404 remains failure",
			span:        getHTTPSpanWithStatusCode(ptrace.SpanKindClient, http.StatusNotFound),
			wantSuccess: false,
		},
		{
			name: "non-error status code applies to server",
			span: getHTTPSpanWithStatusCode(ptrace.SpanKindServer, http.StatusNotFound),
			httpSuccessConfig: httpStatusCodeSuccessConfig{
				NonErrorHTTPStatusCodes: []int{http.StatusNotFound},
			},
			wantSuccess: true,
		},
		{
			name: "non-error status code applies to client",
			span: getHTTPSpanWithStatusCode(ptrace.SpanKindClient, http.StatusNotFound),
			httpSuccessConfig: httpStatusCodeSuccessConfig{
				NonErrorHTTPStatusCodes: []int{http.StatusNotFound},
			},
			wantSuccess: true,
		},
		{
			name: "server otel alignment treats server 404 as success",
			span: getHTTPSpanWithStatusCode(ptrace.SpanKindServer, http.StatusNotFound),
			httpSuccessConfig: httpStatusCodeSuccessConfig{
				AlignHTTPServerRequestSuccessWithOTelSpec: true,
			},
			wantSuccess: true,
		},
		{
			name: "server otel alignment does not affect client 404",
			span: getHTTPSpanWithStatusCode(ptrace.SpanKindClient, http.StatusNotFound),
			httpSuccessConfig: httpStatusCodeSuccessConfig{
				AlignHTTPServerRequestSuccessWithOTelSpec: true,
			},
			wantSuccess: false,
		},
		{
			name: "server otel alignment does not affect consumer 404",
			span: getHTTPSpanWithStatusCode(ptrace.SpanKindConsumer, http.StatusNotFound),
			httpSuccessConfig: httpStatusCodeSuccessConfig{
				AlignHTTPServerRequestSuccessWithOTelSpec: true,
			},
			wantSuccess: false,
		},
		{
			name: "server otel alignment does not affect server 500",
			span: getHTTPSpanWithStatusCode(ptrace.SpanKindServer, http.StatusInternalServerError),
			httpSuccessConfig: httpStatusCodeSuccessConfig{
				AlignHTTPServerRequestSuccessWithOTelSpec: true,
			},
			wantSuccess: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			envelopes, err := spanToEnvelopes(defaultResource, defaultInstrumentationLibrary, tt.span, true, tt.httpSuccessConfig, nil, zap.NewNop())
			assert.NoError(t, err)

			data := envelopes[0].Data.(*contracts.Data).BaseData
			switch typedData := data.(type) {
			case *contracts.RequestData:
				assert.Equal(t, tt.wantSuccess, typedData.Success)
			case *contracts.RemoteDependencyData:
				assert.Equal(t, tt.wantSuccess, typedData.Success)
			default:
				assert.Failf(t, "unexpected envelope data type", "%T", typedData)
			}
		})
	}
}

// Tests proper assignment for an RPC server span
func TestRPCServerSpanToRequestData(t *testing.T) {
	span := getDefaultRPCServerSpan()
	spanAttributes := span.Attributes()

	spanAttributes.PutStr("server.address", "foo")
	spanAttributes.PutInt("server.port", 81)

	spanAttributes.PutStr("network.peer.address", "127.0.0.1")

	envelopes, _ := spanToEnvelopes(defaultResource, defaultInstrumentationLibrary, span, true, httpStatusCodeSuccessConfig{}, nil, zap.NewNop())
	envelope := envelopes[0]
	commonEnvelopeValidations(t, span, envelope, defaultRequestDataEnvelopeName)
	data := envelope.Data.(*contracts.Data).BaseData.(*contracts.RequestData)
	defaultRPCRequestDataValidations(t, span, data, "foo:81")

	// test fallback to peerip
	spanAttributes.PutStr("server.address", "")
	spanAttributes.PutStr("network.peer.address", "127.0.0.1")

	envelopes, _ = spanToEnvelopes(defaultResource, defaultInstrumentationLibrary, span, true, httpStatusCodeSuccessConfig{}, nil, zap.NewNop())
	envelope = envelopes[0]
	data = envelope.Data.(*contracts.Data).BaseData.(*contracts.RequestData)
	defaultRPCRequestDataValidations(t, span, data, "127.0.0.1:81")
}

// Tests proper assignment for an RPC client span
func TestRPCClientSpanToRemoteDependencyData(t *testing.T) {
	span := getDefaultRPCClientSpan()
	spanAttributes := span.Attributes()

	spanAttributes.PutStr("client.address", "foo")
	spanAttributes.PutInt("client.port", 81)
	spanAttributes.PutStr("network.peer.address", "127.0.0.1")

	envelopes, _ := spanToEnvelopes(defaultResource, defaultInstrumentationLibrary, span, true, httpStatusCodeSuccessConfig{}, nil, zap.NewNop())
	envelope := envelopes[0]
	commonEnvelopeValidations(t, span, envelope, defaultRemoteDependencyDataEnvelopeName)
	data := envelope.Data.(*contracts.Data).BaseData.(*contracts.RemoteDependencyData)
	defaultRPCRemoteDependencyDataValidations(t, span, data, "foo:81")

	// test fallback to peerip
	spanAttributes.PutStr("client.address", "")
	spanAttributes.PutStr("network.peer.address", "127.0.0.1")

	envelopes, _ = spanToEnvelopes(defaultResource, defaultInstrumentationLibrary, span, true, httpStatusCodeSuccessConfig{}, nil, zap.NewNop())
	envelope = envelopes[0]
	data = envelope.Data.(*contracts.Data).BaseData.(*contracts.RemoteDependencyData)
	defaultRPCRemoteDependencyDataValidations(t, span, data, "127.0.0.1:81")

	// test RPC error using the deprecated rpc.grpc.status_code attribute
	span.Status().SetCode(ptrace.StatusCodeError)
	span.Status().SetMessage("Resource exhausted")
	spanAttributes.PutInt("rpc.grpc.status_code", 8)

	envelopes, _ = spanToEnvelopes(defaultResource, defaultInstrumentationLibrary, span, true, httpStatusCodeSuccessConfig{}, nil, zap.NewNop())
	envelope = envelopes[0]
	data = envelope.Data.(*contracts.Data).BaseData.(*contracts.RemoteDependencyData)

	assert.Equal(t, "8", data.ResultCode)
	assert.Equal(t, traceutil.StatusCodeStr(span.Status().Code()), data.Properties[attributeOtelStatusCode])
	assert.Equal(t, span.Status().Message(), data.Properties[attributeOtelStatusDescription])
}

// Tests RPC span detection and processing using the new rpc.system.name attribute (semconv v1.39.0+)
func TestRPCNewSemconvSpanDetection(t *testing.T) {
	requiredNewRPCAttributes := map[string]any{
		"rpc.system.name": defaultRPCSystem,
		"server.address":  defaultServerAddress,
	}

	span := getServerSpan(defaultRPCSpanName, requiredNewRPCAttributes)
	spanAttributes := span.Attributes()

	spanAttributes.PutStr("server.address", "foo")
	spanAttributes.PutInt("server.port", 81)

	envelopes, _ := spanToEnvelopes(defaultResource, defaultInstrumentationLibrary, span, true, httpStatusCodeSuccessConfig{}, nil, zap.NewNop())
	envelope := envelopes[0]
	commonEnvelopeValidations(t, span, envelope, defaultRequestDataEnvelopeName)
	data := envelope.Data.(*contracts.Data).BaseData.(*contracts.RequestData)
	defaultRPCRequestDataValidations(t, span, data, "foo:81")
}

// Tests rpc.response.status_code (semconv v1.39.0+) takes precedence over rpc.grpc.status_code
func TestRPCResponseStatusCode(t *testing.T) {
	span := getDefaultRPCClientSpan()
	spanAttributes := span.Attributes()

	spanAttributes.PutStr("client.address", "foo")
	spanAttributes.PutInt("client.port", 81)
	span.Status().SetCode(ptrace.StatusCodeError)
	spanAttributes.PutStr("rpc.response.status_code", "14")

	envelopes, _ := spanToEnvelopes(defaultResource, defaultInstrumentationLibrary, span, true, httpStatusCodeSuccessConfig{}, nil, zap.NewNop())
	envelope := envelopes[0]
	data := envelope.Data.(*contracts.Data).BaseData.(*contracts.RemoteDependencyData)

	assert.Equal(t, "14", data.ResultCode)
}

func TestRPCStatusCode(t *testing.T) {
	span := getDefaultRPCClientSpan()
	spanAttributes := span.Attributes()

	spanAttributes.PutStr("client.address", "foo")
	spanAttributes.PutInt("client.port", 81)
	span.Status().SetCode(ptrace.StatusCodeError)
	spanAttributes.PutInt("rpc.grpc.status_code", 8)
	spanAttributes.PutStr("rpc.response.status_code", "14")
	spanAttributes.PutStr("rpc.status_code", "2")

	envelopes, _ := spanToEnvelopes(defaultResource, defaultInstrumentationLibrary, span, true, httpStatusCodeSuccessConfig{}, nil, zap.NewNop())
	envelope := envelopes[0]
	data := envelope.Data.(*contracts.Data).BaseData.(*contracts.RemoteDependencyData)

	assert.Equal(t, "2", data.ResultCode)
}

// Tests proper assignment for a Database client span
func TestDatabaseClientSpanToRemoteDependencyData(t *testing.T) {
	span := getDefaultDatabaseClientSpan()
	spanAttributes := span.Attributes()

	spanAttributes.PutStr("db.query.text", defaultDBStatement)
	spanAttributes.PutStr("client.address", "foo")
	spanAttributes.PutInt("client.port", 81)

	envelopes, _ := spanToEnvelopes(defaultResource, defaultInstrumentationLibrary, span, true, httpStatusCodeSuccessConfig{}, nil, zap.NewNop())
	envelope := envelopes[0]
	commonEnvelopeValidations(t, span, envelopes[0], defaultRemoteDependencyDataEnvelopeName)
	data := envelope.Data.(*contracts.Data).BaseData.(*contracts.RemoteDependencyData)
	defaultDatabaseRemoteDependencyDataValidations(t, span, data)

	assert.Equal(t, "foo:81", data.Target)
	assert.Equal(t, defaultDBStatement, data.Data)

	// Test the fallback to data.Data fallback to DBOperation
	spanAttributes.PutStr("db.query.text", "")
	spanAttributes.PutStr("db.query.text", defaultDBOperation)

	envelopes, _ = spanToEnvelopes(defaultResource, defaultInstrumentationLibrary, span, true, httpStatusCodeSuccessConfig{}, nil, zap.NewNop())
	envelope = envelopes[0]
	data = envelope.Data.(*contracts.Data).BaseData.(*contracts.RemoteDependencyData)
	assert.Equal(t, defaultDBOperation, data.Data)
}

// Tests proper assignment for a Messaging consumer span
func TestMessagingConsumerSpanToRequestData(t *testing.T) {
	span := getDefaultMessagingConsumerSpan()
	spanAttributes := span.Attributes()

	spanAttributes.PutStr("server.address", "foo")
	spanAttributes.PutInt("server.port", 81)

	envelopes, _ := spanToEnvelopes(defaultResource, defaultInstrumentationLibrary, span, true, httpStatusCodeSuccessConfig{}, nil, zap.NewNop())
	envelope := envelopes[0]
	commonEnvelopeValidations(t, span, envelope, defaultRequestDataEnvelopeName)
	data := envelope.Data.(*contracts.Data).BaseData.(*contracts.RequestData)
	defaultMessagingRequestDataValidations(t, span, data)

	envelopes, _ = spanToEnvelopes(defaultResource, defaultInstrumentationLibrary, span, true, httpStatusCodeSuccessConfig{}, nil, zap.NewNop())
	envelope = envelopes[0]
	data = envelope.Data.(*contracts.Data).BaseData.(*contracts.RequestData)

	assert.Equal(t, "foo:81", data.Source)
}

// Tests proper assignment for a Messaging producer span
func TestMessagingProducerSpanToRequestData(t *testing.T) {
	span := getDefaultMessagingProducerSpan()
	spanAttributes := span.Attributes()

	spanAttributes.PutStr("client.address", "foo")
	spanAttributes.PutInt("client.port", 81)

	envelopes, _ := spanToEnvelopes(defaultResource, defaultInstrumentationLibrary, span, true, httpStatusCodeSuccessConfig{}, nil, zap.NewNop())
	envelope := envelopes[0]
	commonEnvelopeValidations(t, span, envelope, defaultRemoteDependencyDataEnvelopeName)
	data := envelope.Data.(*contracts.Data).BaseData.(*contracts.RemoteDependencyData)
	defaultMessagingRemoteDependencyDataValidations(t, span, data)

	envelopes, _ = spanToEnvelopes(defaultResource, defaultInstrumentationLibrary, span, true, httpStatusCodeSuccessConfig{}, nil, zap.NewNop())
	envelope = envelopes[0]
	data = envelope.Data.(*contracts.Data).BaseData.(*contracts.RemoteDependencyData)

	assert.Equal(t, "foo:81", data.Target)
}

// Tests proper assignment for an internal span and enduser.id
func TestUnknownInternalSpanToRemoteDependencyData(t *testing.T) {
	span := getDefaultInternalSpan()
	spanAttributes := span.Attributes()

	spanAttributes.PutStr("foo", "bar")
	spanAttributes.PutStr("enduser.id", "4567")

	envelopes, _ := spanToEnvelopes(defaultResource, defaultInstrumentationLibrary, span, true, httpStatusCodeSuccessConfig{}, nil, zap.NewNop())
	envelope := envelopes[0]
	commonEnvelopeValidations(t, span, envelope, defaultRemoteDependencyDataEnvelopeName)
	data := envelope.Data.(*contracts.Data).BaseData.(*contracts.RemoteDependencyData)
	defaultInternalRemoteDependencyDataValidations(t, span, data)
	assert.Equal(t, "4567", envelope.Tags[contracts.UserId])
}

func TestSpanKindFallbackToInProcRemoteDependencyData(t *testing.T) {
	for _, kind := range []ptrace.SpanKind{ptrace.SpanKindUnspecified, -1, 99} {
		t.Run(fmt.Sprintf("kind_%d", kind), func(t *testing.T) {
			span := getDefaultInternalSpan()
			span.SetKind(kind)

			envelopes, err := spanToEnvelopes(defaultResource, defaultInstrumentationLibrary, span, true, httpStatusCodeSuccessConfig{}, nil, zap.NewNop())
			require.NoError(t, err)
			require.Len(t, envelopes, 1)
			envelope := envelopes[0]
			commonEnvelopeValidations(t, span, envelope, defaultRemoteDependencyDataEnvelopeName)
			data := envelope.Data.(*contracts.Data).BaseData.(*contracts.RemoteDependencyData)
			defaultInternalRemoteDependencyDataValidations(t, span, data)
		})
	}
}

func TestSpanWithEventsToEnvelopes(t *testing.T) {
	span := getDefaultRPCClientSpan()

	spanEvent := getSpanEvent("foo", map[string]any{"bar": "baz"})
	spanEvent.CopyTo(span.Events().AppendEmpty())

	exceptionType := "foo"
	exceptionMessage := "bar"
	exceptionStackTrace := "baz"

	exceptionEvent := getSpanEvent("exception", map[string]any{
		"exception.type":       exceptionType,
		"exception.message":    exceptionMessage,
		"exception.stacktrace": exceptionStackTrace,
	})

	exceptionEvent.CopyTo(span.Events().AppendEmpty())

	envelopes, _ := spanToEnvelopes(defaultResource, defaultInstrumentationLibrary, span, true, httpStatusCodeSuccessConfig{}, nil, zap.NewNop())

	assert.NotNil(t, envelopes)
	assert.Len(t, envelopes, 3)

	validateEnvelope := func(spanEvent ptrace.SpanEvent, envelope *contracts.Envelope, targetEnvelopeName string) {
		assert.Equal(t, targetEnvelopeName, envelope.Name)
		assert.Equal(t, toTime(spanEvent.Timestamp()).Format(time.RFC3339Nano), envelope.Time)
		assert.Equal(t, defaultTraceIDAsHex, envelope.Tags[contracts.OperationId])
		assert.Equal(t, defaultSpanIDAsHex, envelope.Tags[contracts.OperationParentId])
		assert.Equal(t, defaultServiceNamespace+"."+defaultServiceName, envelope.Tags[contracts.CloudRole])
		assert.Equal(t, defaultServiceInstance, envelope.Tags[contracts.CloudRoleInstance])
		assert.Equal(t, defaultServiceVersion, envelope.Tags[contracts.ApplicationVersion])
		assert.Equal(t, defaultDeviceManufacturer, envelope.Tags[contracts.DeviceModel])
		assert.Equal(t, defaultDeviceModelIdentifier, envelope.Tags[contracts.DeviceType])
		assert.Equal(t, defaultOSName+" "+defaultOSVersion, envelope.Tags[contracts.DeviceOSVersion])
		assert.Contains(t, envelope.Tags[contracts.InternalSdkVersion], "otelc-")
		assert.NotNil(t, envelope.Data)
	}

	// We are ignoring the first envelope which is the span. Tested elsewhere
	validateEnvelope(spanEvent, envelopes[1], defaultMessageDataEnvelopeName)
	messageData := envelopes[1].Data.(*contracts.Data).BaseData.(*contracts.MessageData)
	assert.Equal(t, "foo", messageData.Message)

	validateEnvelope(exceptionEvent, envelopes[2], defaultExceptionDataEnvelopeName)
	exceptionData := envelopes[2].Data.(*contracts.Data).BaseData.(*contracts.ExceptionData)
	exceptionDetails := exceptionData.Exceptions[0]
	assert.Equal(t, exceptionType, exceptionDetails.TypeName)
	assert.Equal(t, exceptionMessage, exceptionDetails.Message)
	assert.Equal(t, exceptionStackTrace, exceptionDetails.Stack)
}

func TestSanitize(t *testing.T) {
	sanitizeFunc := func() []string {
		warnings := [4]string{
			"John",
			"Paul",
			"George",
			"Ringo",
		}

		return warnings[:]
	}

	warningCounter := 0
	warningCallback := func(string) {
		warningCounter++
	}

	sanitizeWithCallback(sanitizeFunc, warningCallback, zap.NewNop())
	assert.Equal(t, 4, warningCounter)
}

// Tests proper conversion of span links to envelope tags
func TestApplyLinksToEnvelope(t *testing.T) {
	properties := make(map[string]string)

	span := ptrace.NewSpan()

	link := span.Links().AppendEmpty()
	link.SetTraceID([16]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16})
	link.SetSpanID([8]byte{1, 2, 3, 4, 5, 6, 7, 8})

	link2 := span.Links().AppendEmpty()
	link2.SetTraceID([16]byte{16, 15, 14, 13, 12, 11, 10, 9, 8, 7, 6, 5, 4, 3, 2, 1})
	link2.SetSpanID([8]byte{8, 7, 6, 5, 4, 3, 2, 1})

	applyLinksToDataProperties(properties, span.Links(), zap.NewNop())

	expectedLinks := []msLink{
		{
			OperationID: "0102030405060708090a0b0c0d0e0f10",
			ID:          "0102030405060708",
		},
		{
			OperationID: "100f0e0d0c0b0a090807060504030201",
			ID:          "0807060504030201",
		},
	}

	linksJSON := properties[msLinks]
	assert.NotEmpty(t, linksJSON)

	var actualLinks []msLink
	err := json.Unmarshal([]byte(linksJSON), &actualLinks)
	assert.NoError(t, err)
	assert.Equal(t, expectedLinks, actualLinks)
}

// Tests handling of empty span links
func TestApplyLinksToEnvelopeWithNoLinks(t *testing.T) {
	properties := make(map[string]string)

	span := ptrace.NewSpan()
	applyLinksToDataProperties(properties, span.Links(), zap.NewNop())

	_, exists := properties[msLinks]
	assert.False(t, exists)
}

/*
These methods are for handling some common validations
*/
func commonEnvelopeValidations(
	t *testing.T,
	span ptrace.Span,
	envelope *contracts.Envelope,
	expectedEnvelopeName string,
) {
	assert.NotNil(t, envelope)
	assert.Equal(t, expectedEnvelopeName, envelope.Name)
	assert.Equal(t, toTime(span.StartTimestamp()).Format(time.RFC3339Nano), envelope.Time)
	assert.Equal(t, defaultTraceIDAsHex, envelope.Tags[contracts.OperationId])
	assert.Equal(t, defaultParentSpanIDAsHex, envelope.Tags[contracts.OperationParentId])
	assert.Equal(t, defaultServiceNamespace+"."+defaultServiceName, envelope.Tags[contracts.CloudRole])
	assert.Equal(t, defaultServiceInstance, envelope.Tags[contracts.CloudRoleInstance])
	assert.Equal(t, defaultServiceVersion, envelope.Tags[contracts.ApplicationVersion])
	assert.Equal(t, defaultDeviceManufacturer, envelope.Tags[contracts.DeviceModel])
	assert.Equal(t, defaultDeviceModelIdentifier, envelope.Tags[contracts.DeviceType])
	assert.Equal(t, defaultOSName+" "+defaultOSVersion, envelope.Tags[contracts.DeviceOSVersion])
	assert.Contains(t, envelope.Tags[contracts.InternalSdkVersion], "otelc-")
	assert.NotNil(t, envelope.Data)

	if expectedEnvelopeName == defaultRequestDataEnvelopeName {
		requestData := envelope.Data.(*contracts.Data).BaseData.(*contracts.RequestData)
		assert.Equal(t, requestData.Name, envelope.Tags[contracts.OperationName])
	}
}

// Validate common stuff across any Span -> RequestData translation
func commonRequestDataValidations(
	t *testing.T,
	span ptrace.Span,
	data *contracts.RequestData,
) {
	assertAttributesCopiedToProperties(t, span.Attributes(), data.Properties)
	assert.Equal(t, defaultSpanIDAsHex, data.Id)
	assert.Equal(t, defaultSpanDuration, data.Duration)

	assert.Equal(t, defaultScopeName, data.Properties[instrumentationLibraryName])
	assert.Equal(t, defaultScopeVersion, data.Properties[instrumentationLibraryVersion])
}

// Validate common RequestData values for HTTP Spans created using the default test values
func defaultHTTPRequestDataValidations(
	t *testing.T,
	span ptrace.Span,
	data *contracts.RequestData,
) {
	commonRequestDataValidations(t, span, data)

	assert.Equal(t, defaultHTTPStatusCodeAsString, data.ResponseCode)
	assert.Equal(t, defaultHTTPStatusCode <= 399, data.Success)
	assert.Equal(t, defaultHTTPMethod+" "+defaultHTTPServerSpanName, data.Name)
}

// Validate common stuff across any Span -> RemoteDependencyData translation
func commonRemoteDependencyDataValidations(
	t *testing.T,
	span ptrace.Span,
	data *contracts.RemoteDependencyData,
) {
	assertAttributesCopiedToProperties(t, span.Attributes(), data.Properties)
	assert.Equal(t, defaultSpanIDAsHex, data.Id)
	assert.Equal(t, defaultSpanDuration, data.Duration)
}

// Validate common RemoteDependencyData values for HTTP Spans created using the default test values
func defaultHTTPRemoteDependencyDataValidations(
	t *testing.T,
	span ptrace.Span,
	data *contracts.RemoteDependencyData,
) {
	commonRemoteDependencyDataValidations(t, span, data)

	assert.Equal(t, defaultHTTPStatusCodeAsString, data.ResultCode)
	assert.Equal(t, defaultHTTPStatusCode >= 200 && defaultHTTPStatusCode <= 299, data.Success)
	assert.Equal(t, defaultHTTPClientSpanName, data.Name)
	assert.Equal(t, "HTTP", data.Type)
}

func defaultRPCRequestDataValidations(
	t *testing.T,
	span ptrace.Span,
	data *contracts.RequestData,
	expectedDataSource string,
) {
	commonRequestDataValidations(t, span, data)

	assert.Equal(t, defaultRPCStatusCodeAsString, data.ResponseCode)
	assert.True(t, data.Success)
	assert.Equal(t, defaultRPCSystem+" "+defaultRPCSpanName, data.Name)
	assert.Equal(t, data.Name, data.Url)
	assert.Equal(t, expectedDataSource, data.Source)
}

func defaultRPCRemoteDependencyDataValidations(
	t *testing.T,
	span ptrace.Span,
	data *contracts.RemoteDependencyData,
	expectedDataTarget string,
) {
	commonRemoteDependencyDataValidations(t, span, data)

	assert.Equal(t, defaultRPCStatusCodeAsString, data.ResultCode)
	assert.True(t, data.Success)
	assert.Equal(t, defaultRPCSpanName, data.Name)
	assert.Equal(t, defaultRPCSystem, data.Type)

	// .Data should be set to .Name. .Name contains the full RPC method name
	assert.Equal(t, data.Name, data.Data)
	assert.Equal(t, expectedDataTarget, data.Target)
}

func defaultDatabaseRemoteDependencyDataValidations(
	t *testing.T,
	span ptrace.Span,
	data *contracts.RemoteDependencyData,
) {
	commonRemoteDependencyDataValidations(t, span, data)

	assert.Equal(t, defaultDatabaseStatusCodeAsString, data.ResultCode)
	assert.True(t, data.Success)
	assert.Equal(t, defaultDBSpanName, data.Name)
	assert.Equal(t, defaultDBSystem, data.Type)
}

func defaultMessagingRequestDataValidations(
	t *testing.T,
	span ptrace.Span,
	data *contracts.RequestData,
) {
	commonRequestDataValidations(t, span, data)

	assert.Equal(t, defaultMessagingStatusCodeAsString, data.ResponseCode)
	assert.True(t, data.Success)
	assert.Equal(t, defaultMessagingDestination, data.Name)
}

func defaultMessagingRemoteDependencyDataValidations(
	t *testing.T,
	span ptrace.Span,
	data *contracts.RemoteDependencyData,
) {
	commonRemoteDependencyDataValidations(t, span, data)

	assert.Equal(t, defaultMessagingStatusCodeAsString, data.ResultCode)
	assert.True(t, data.Success)
	assert.Equal(t, defaultMessagingDestination, data.Name)
	assert.Equal(t, defaultMessagingSystem, data.Type)
}

func defaultInternalRemoteDependencyDataValidations(
	t *testing.T,
	span ptrace.Span,
	data *contracts.RemoteDependencyData,
) {
	assertAttributesCopiedToProperties(t, span.Attributes(), data.Properties)
	assert.Equal(t, "InProc", data.Type)
}

// Verifies that all attributes are copies to either the properties maps of the envelope's data element
func assertAttributesCopiedToProperties(
	t *testing.T,
	attributeMap pcommon.Map,
	properties map[string]string,
) {
	for k, v := range attributeMap.All() {
		p, exists := properties[k]
		assert.True(t, exists)

		switch v.Type() {
		case pcommon.ValueTypeStr:
			assert.Equal(t, v.Str(), p)
		case pcommon.ValueTypeBool:
			assert.Equal(t, strconv.FormatBool(v.Bool()), p)
		case pcommon.ValueTypeInt:
			assert.Equal(t, strconv.FormatInt(v.Int(), 10), p)
		case pcommon.ValueTypeDouble:
			assert.Equal(t, strconv.FormatFloat(v.Double(), 'f', -1, 64), p)
		}
	}
}

/*
The remainder of these methods are for building up test assets
*/
func getSpan(spanName string, spanKind ptrace.SpanKind, initialAttributes map[string]any) ptrace.Span {
	span := ptrace.NewSpan()
	span.SetTraceID(defaultTraceID)
	span.SetSpanID(defaultSpanID)
	span.SetParentSpanID(defaultParentSpanID)
	span.SetName(spanName)
	span.SetKind(spanKind)
	span.SetStartTimestamp(defaultSpanStartTime)
	span.SetEndTimestamp(defaultSpanEndTme)
	//nolint:errcheck
	span.Attributes().FromRaw(initialAttributes)
	return span
}

// Returns a default span event
func getSpanEvent(name string, initialAttributes map[string]any) ptrace.SpanEvent {
	spanEvent := ptrace.NewSpanEvent()
	spanEvent.SetName(name)
	spanEvent.SetTimestamp(defaultSpanEventTime)
	//nolint:errcheck
	spanEvent.Attributes().FromRaw(initialAttributes)
	return spanEvent
}

// Returns a default server span
func getServerSpan(spanName string, initialAttributes map[string]any) ptrace.Span {
	return getSpan(spanName, ptrace.SpanKindServer, initialAttributes)
}

// Returns a default client span
func getClientSpan(spanName string, initialAttributes map[string]any) ptrace.Span {
	return getSpan(spanName, ptrace.SpanKindClient, initialAttributes)
}

// Returns a default consumer span
func getConsumerSpan(spanName string, initialAttributes map[string]any) ptrace.Span {
	return getSpan(spanName, ptrace.SpanKindConsumer, initialAttributes)
}

// Returns a default producer span
func getProducerSpan(spanName string, initialAttributes map[string]any) ptrace.Span {
	return getSpan(spanName, ptrace.SpanKindProducer, initialAttributes)
}

// Returns a default internal span
func getInternalSpan(spanName string, initialAttributes map[string]any) ptrace.Span {
	return getSpan(spanName, ptrace.SpanKindInternal, initialAttributes)
}

func getDefaultHTTPServerSpan() ptrace.Span {
	return getServerSpan(
		defaultHTTPServerSpanName,
		requiredHTTPAttributes,
	)
}

func getDefaultHTTPClientSpan() ptrace.Span {
	return getClientSpan(
		defaultHTTPClientSpanName,
		requiredHTTPAttributes,
	)
}

func getHTTPSpanWithStatusCode(spanKind ptrace.SpanKind, statusCode int) ptrace.Span {
	span := getSpan(defaultHTTPClientSpanName, spanKind, requiredHTTPAttributes)
	span.Attributes().PutInt("http.response.status_code", int64(statusCode))
	return span
}

func getDefaultRPCServerSpan() ptrace.Span {
	return getServerSpan(
		defaultRPCSpanName,
		requiredRPCAttributes,
	)
}

func getDefaultRPCClientSpan() ptrace.Span {
	return getClientSpan(
		defaultRPCSpanName,
		requiredRPCAttributes,
	)
}

func getDefaultDatabaseClientSpan() ptrace.Span {
	return getClientSpan(
		defaultDBSpanName,
		requiredDatabaseAttributes,
	)
}

func getDefaultMessagingConsumerSpan() ptrace.Span {
	return getConsumerSpan(
		defaultMessagingSpanName,
		requiredMessagingAttributes,
	)
}

func getDefaultMessagingProducerSpan() ptrace.Span {
	return getProducerSpan(
		defaultMessagingSpanName,
		requiredMessagingAttributes,
	)
}

func getDefaultInternalSpan() ptrace.Span {
	return getInternalSpan(
		defaultInternalSpanName,
		map[string]any{},
	)
}

// Returns a default Resource
func getResource() pcommon.Resource {
	r := pcommon.NewResource()
	r.Attributes().PutStr("service.name", defaultServiceName)
	r.Attributes().PutStr("service.namespace", defaultServiceNamespace)
	r.Attributes().PutStr("service.instance.id", defaultServiceInstance)
	r.Attributes().PutStr("service.version", defaultServiceVersion)
	r.Attributes().PutStr("device.manufacturer", defaultDeviceManufacturer)
	r.Attributes().PutStr("device.model.identifier", defaultDeviceModelIdentifier)
	r.Attributes().PutStr("os.name", defaultOSName)
	r.Attributes().PutStr("os.version", defaultOSVersion)
	return r
}

// Returns a default instrumentation library
func getScope() pcommon.InstrumentationScope {
	il := pcommon.NewInstrumentationScope()
	il.SetName(defaultScopeName)
	il.SetVersion(defaultScopeVersion)
	return il
}
