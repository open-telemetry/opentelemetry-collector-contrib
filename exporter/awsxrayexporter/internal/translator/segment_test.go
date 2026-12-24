// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package translator

import (
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/featuregate"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/ptrace"

	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/awsxrayexporter/internal/metadata"
	awsxray "github.com/open-telemetry/opentelemetry-collector-contrib/internal/aws/xray"
)

const (
	resourceStringKey = "string.key"
	resourceIntKey    = "int.key"
	resourceDoubleKey = "double.key"
	resourceBoolKey   = "bool.key"
	resourceMapKey    = "map.key"
	resourceArrayKey  = "array.key"
)

var testWriters = newWriterPool(2048)

func setAllowDot(tb testing.TB, value bool) {
	tb.Helper()

	prev := metadata.ExporterXrayAllowDotFeatureGate.IsEnabled()

	require.NoError(tb, featuregate.GlobalRegistry().Set(
		metadata.ExporterXrayAllowDotFeatureGate.ID(),
		value,
	))

	tb.Cleanup(func() {
		require.NoError(tb, featuregate.GlobalRegistry().Set(
			metadata.ExporterXrayAllowDotFeatureGate.ID(),
			prev,
		))
	})
}

func TestClientSpanWithRpcAwsSdkClientAttributes(t *testing.T) {
	spanName := "AmazonDynamoDB.getItem"
	parentSpanID := newSegmentID()
	user := "testingT"
	attributes := make(map[string]any)
	attributes["http.method"] = http.MethodPost
	attributes["http.scheme"] = "https"
	attributes["http.host"] = "dynamodb.us-east-1.amazonaws.com"
	attributes["http.target"] = "/"
	attributes["rpc.service"] = "DynamoDB"
	attributes["rpc.method"] = "GetItem"
	attributes["rpc.system"] = "aws-api"
	attributes[awsxray.AWSRequestIDAttribute] = "18BO1FEPJSSAOGNJEDPTPCMIU7VV4KQNSO5AEMVJF66Q9ASUAAJG"
	attributes[awsxray.AWSTableNameAttribute] = "otel-dev-Testing"
	resource := constructDefaultResource()
	span := constructClientSpan(parentSpanID, spanName, 0, "OK", attributes)

	segment, _ := MakeSegment(span, resource, nil, false, nil, false)
	assert.Equal(t, "DynamoDB", *segment.Name)
	assert.Equal(t, "aws", *segment.Namespace)
	assert.Equal(t, "GetItem", *segment.AWS.Operation)
	assert.Equal(t, "subsegment", *segment.Type)

	jsonStr, err := MakeSegmentDocumentString(span, resource, nil, false, nil, false)

	assert.NotNil(t, jsonStr)
	assert.NoError(t, err)
	assert.Contains(t, jsonStr, "DynamoDB")
	assert.Contains(t, jsonStr, "GetItem")
	assert.NotContains(t, jsonStr, user)
	assert.NotContains(t, jsonStr, "user")
}

func TestClientSpanWithLegacyAwsSdkClientAttributes(t *testing.T) {
	spanName := "AmazonDynamoDB.getItem"
	parentSpanID := newSegmentID()
	user := "testingT"
	attributes := make(map[string]any)
	attributes["http.method"] = http.MethodPost
	attributes["http.scheme"] = "https"
	attributes["http.host"] = "dynamodb.us-east-1.amazonaws.com"
	attributes["http.target"] = "/"
	attributes[awsxray.AWSServiceAttribute] = "DynamoDB"
	attributes["rpc.method"] = "IncorrectAWSSDKOperation"
	attributes[awsxray.AWSOperationAttribute] = "GetItem"
	attributes[awsxray.AWSRequestIDAttribute] = "18BO1FEPJSSAOGNJEDPTPCMIU7VV4KQNSO5AEMVJF66Q9ASUAAJG"
	attributes[awsxray.AWSTableNameAttribute] = "otel-dev-Testing"
	resource := constructDefaultResource()
	span := constructClientSpan(parentSpanID, spanName, 0, "OK", attributes)

	segment, _ := MakeSegment(span, resource, nil, false, nil, false)
	assert.Equal(t, "DynamoDB", *segment.Name)
	assert.Equal(t, "aws", *segment.Namespace)
	assert.Equal(t, "GetItem", *segment.AWS.Operation)
	assert.Equal(t, "subsegment", *segment.Type)

	jsonStr, err := MakeSegmentDocumentString(span, resource, nil, false, nil, false)

	assert.NotNil(t, jsonStr)
	assert.NoError(t, err)
	assert.Contains(t, jsonStr, "DynamoDB")
	assert.Contains(t, jsonStr, "GetItem")
	assert.NotContains(t, jsonStr, user)
	assert.NotContains(t, jsonStr, "user")
}

func TestClientSpanWithPeerService(t *testing.T) {
	spanName := "AmazonDynamoDB.getItem"
	parentSpanID := newSegmentID()
	attributes := make(map[string]any)
	attributes["http.method"] = http.MethodPost
	attributes["http.scheme"] = "https"
	attributes["http.host"] = "dynamodb.us-east-1.amazonaws.com"
	attributes["http.target"] = "/"
	attributes["peer.service"] = "cats-table"
	attributes[awsxray.AWSServiceAttribute] = "DynamoDB"
	attributes[awsxray.AWSOperationAttribute] = "GetItem"
	attributes[awsxray.AWSRequestIDAttribute] = "18BO1FEPJSSAOGNJEDPTPCMIU7VV4KQNSO5AEMVJF66Q9ASUAAJG"
	attributes[awsxray.AWSTableNameAttribute] = "otel-dev-Testing"
	resource := constructDefaultResource()
	span := constructClientSpan(parentSpanID, spanName, 0, "OK", attributes)

	segment, _ := MakeSegment(span, resource, nil, false, nil, false)
	assert.Equal(t, "cats-table", *segment.Name)
}

func TestServerSpanWithInternalServerError(t *testing.T) {
	spanName := "/api/locations"
	parentSpanID := newSegmentID()
	errorMessage := "java.lang.NullPointerException"
	userAgent := "PostmanRuntime/7.21.0"
	enduser := "go.tester@example.com"
	attributes := make(map[string]any)
	attributes["http.method"] = http.MethodPost
	attributes["http.url"] = "https://api.example.org/api/locations"
	attributes["http.target"] = "/api/locations"
	attributes["http.response.status_code"] = 500
	attributes["http.status_text"] = "java.lang.NullPointerException"
	attributes["http.user_agent"] = userAgent
	attributes["enduser.id"] = enduser
	resource := constructDefaultResource()
	span := constructServerSpan(parentSpanID, spanName, ptrace.StatusCodeError, errorMessage, attributes)
	timeEvents := constructTimedEventsWithSentMessageEvent(span.StartTimestamp())
	timeEvents.CopyTo(span.Events())

	segment, _ := MakeSegment(span, resource, nil, false, nil, false)

	assert.NotNil(t, segment)
	assert.NotNil(t, segment.Cause)
	assert.Equal(t, "signup_aggregator", *segment.Name)
	assert.True(t, *segment.Fault)
}

func TestEnduserIDMapsToSegmentUser(t *testing.T) {
	attributes := map[string]any{"enduser.id": "go.tester@example.com", "http.method": http.MethodGet}
	span := constructServerSpan(newSegmentID(), "/api/locations", ptrace.StatusCodeOk, "", attributes)

	// indexAllAttrs makes any attribute left over after the user mapping show up as an annotation.
	segment, err := MakeSegment(span, constructDefaultResource(), nil, true, nil, false)
	require.NoError(t, err)

	assert.Equal(t, "go.tester@example.com", deref(segment.User))
	assert.NotContains(t, segmentDocument(t, segment), "enduser")
}

func TestServerSpanWithThrottle(t *testing.T) {
	spanName := "/api/locations"
	parentSpanID := newSegmentID()
	errorMessage := "java.lang.NullPointerException"
	userAgent := "PostmanRuntime/7.21.0"
	enduser := "go.tester@example.com"
	attributes := make(map[string]any)
	attributes["http.method"] = http.MethodPost
	attributes["http.url"] = "https://api.example.org/api/locations"
	attributes["http.target"] = "/api/locations"
	attributes["http.response.status_code"] = 429
	attributes["http.status_text"] = "java.lang.NullPointerException"
	attributes["http.user_agent"] = userAgent
	attributes["enduser.id"] = enduser
	resource := constructDefaultResource()
	span := constructServerSpan(parentSpanID, spanName, ptrace.StatusCodeError, errorMessage, attributes)
	timeEvents := constructTimedEventsWithSentMessageEvent(span.StartTimestamp())
	timeEvents.CopyTo(span.Events())

	segment, _ := MakeSegment(span, resource, nil, false, nil, false)

	assert.NotNil(t, segment)
	assert.NotNil(t, segment.Cause)
	assert.Equal(t, "signup_aggregator", *segment.Name)
	assert.False(t, *segment.Fault)
	assert.True(t, *segment.Error)
	assert.True(t, *segment.Throttle)
}

func TestServerSpanNoParentId(t *testing.T) {
	spanName := "/api/locations"
	parentSpanID := pcommon.NewSpanIDEmpty()
	resource := constructDefaultResource()
	span := constructServerSpan(parentSpanID, spanName, ptrace.StatusCodeOk, "OK", nil)

	segment, _ := MakeSegment(span, resource, nil, false, nil, false)

	assert.Empty(t, segment.ParentID)
}

func TestSpanNoParentId(t *testing.T) {
	span := ptrace.NewSpan()
	span.SetName("my-topic send")
	span.SetTraceID(newTraceID())
	span.SetSpanID(newSegmentID())
	span.SetParentSpanID(pcommon.NewSpanIDEmpty())
	span.SetKind(ptrace.SpanKindProducer)
	span.SetStartTimestamp(pcommon.NewTimestampFromTime(time.Now()))
	span.SetEndTimestamp(pcommon.NewTimestampFromTime(time.Now().Add(10)))
	resource := pcommon.NewResource()
	segment, _ := MakeSegment(span, resource, nil, false, nil, false)

	assert.Empty(t, segment.ParentID)
	assert.Nil(t, segment.Type)
}

func TestSpanWithNoStatus(t *testing.T) {
	span := ptrace.NewSpan()
	span.SetTraceID(newTraceID())
	span.SetSpanID(newSegmentID())
	span.SetParentSpanID(newSegmentID())
	span.SetKind(ptrace.SpanKindServer)
	span.SetStartTimestamp(pcommon.NewTimestampFromTime(time.Now()))
	span.SetEndTimestamp(pcommon.NewTimestampFromTime(time.Now().Add(10)))

	resource := pcommon.NewResource()
	segment, _ := MakeSegment(span, resource, nil, false, nil, false)
	assert.NotNil(t, segment)
}

func TestClientSpanDBSegmentNameWithEmitV1DB(t *testing.T) {
	enableGate(t, metadata.ExporterAwsxrayEmitV1DBConventionsFeatureGate)

	tests := []struct {
		name       string
		attributes map[string]any
		want       string
	}{
		{
			name:       "namespace and server address",
			attributes: map[string]any{"db.system.name": "mysql", "db.namespace": "customers", "server.address": "db.dev.example.com"},
			want:       "customers@db.dev.example.com",
		},
		{
			name:       "namespace only",
			attributes: map[string]any{"db.system.name": "mysql", "db.namespace": "customers"},
			want:       "customers",
		},
		{
			name: "new attributes win over legacy",
			attributes: map[string]any{
				"db.system.name": "mysql", "db.namespace": "customers", "server.address": "db.dev.example.com",
				"db.system": "mysql", "db.name": "legacy", "db.connection_string": "jdbc:mysql://legacy.example.com:3306",
			},
			want: "customers@db.dev.example.com",
		},
		{
			name:       "legacy fallback",
			attributes: map[string]any{"db.system": "mysql", "db.name": "legacy", "db.connection_string": "jdbc:mysql://legacy.example.com:3306"},
			want:       "legacy@legacy.example.com",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			span := constructClientSpan(newSegmentID(), "SELECT", ptrace.StatusCodeUnset, "OK", tt.attributes)
			segment, err := MakeSegment(span, constructDefaultResource(), nil, false, nil, false)
			require.NoError(t, err)
			assert.Equal(t, tt.want, *segment.Name)
		})
	}
}

func TestClientSpanWithDbComponent(t *testing.T) {
	spanName := "call update_user_preference( ?, ?, ? )"
	parentSpanID := newSegmentID()
	enterpriseAppID := "25F2E73B-4769-4C79-9DF3-7EBE85D571EA"
	attributes := make(map[string]any)
	attributes["db.system"] = "mysql"
	attributes["db.name"] = "customers"
	attributes["db.statement"] = spanName
	attributes["db.user"] = "userprefsvc"
	attributes["db.connection_string"] = "jdbc:mysql://db.dev.example.com:3306"
	attributes["net.peer.name"] = "db.dev.example.com"
	attributes["net.peer.port"] = "3306"
	attributes["enterprise.app.id"] = enterpriseAppID
	resource := constructDefaultResource()
	span := constructClientSpan(parentSpanID, spanName, ptrace.StatusCodeUnset, "OK", attributes)

	segment, _ := MakeSegment(span, resource, nil, false, nil, false)

	assert.NotNil(t, segment)
	assert.NotNil(t, segment.SQL)
	assert.NotNil(t, segment.Service)
	assert.NotNil(t, segment.AWS)
	assert.NotNil(t, segment.Metadata)
	assert.Empty(t, segment.Annotations)
	assert.Equal(t, enterpriseAppID, segment.Metadata["default"]["enterprise.app.id"])
	assert.Nil(t, segment.Cause)
	assert.Nil(t, segment.HTTP)
	assert.Equal(t, "customers@db.dev.example.com", *segment.Name)
	assert.False(t, *segment.Fault)
	assert.False(t, *segment.Error)
	assert.Equal(t, "remote", *segment.Namespace)

	w := testWriters.borrow()
	require.NoError(t, w.Encode(segment))
	jsonStr := w.String()
	testWriters.release(w)
	assert.Contains(t, jsonStr, spanName)
	assert.Contains(t, jsonStr, enterpriseAppID)
}

func TestClientSpanWithHttpHost(t *testing.T) {
	spanName := "GET /"
	parentSpanID := newSegmentID()
	attributes := make(map[string]any)
	attributes["http.method"] = http.MethodGet
	attributes["http.scheme"] = "https"
	attributes["net.peer.ip"] = "2607:f8b0:4000:80c::2004"
	attributes["net.peer.port"] = "9443"
	attributes["http.target"] = "/"
	attributes["http.host"] = "foo.com"
	attributes["net.peer.name"] = "bar.com"
	resource := constructDefaultResource()
	span := constructClientSpan(parentSpanID, spanName, ptrace.StatusCodeUnset, "OK", attributes)

	segment, _ := MakeSegment(span, resource, nil, false, nil, false)

	assert.NotNil(t, segment)
	assert.Equal(t, "foo.com", *segment.Name)
}

func TestClientSpanWithoutHttpHost(t *testing.T) {
	spanName := "GET /"
	parentSpanID := newSegmentID()
	attributes := make(map[string]any)
	attributes["http.method"] = http.MethodGet
	attributes["http.scheme"] = "https"
	attributes["net.peer.ip"] = "2607:f8b0:4000:80c::2004"
	attributes["net.peer.port"] = "9443"
	attributes["http.target"] = "/"
	attributes["net.peer.name"] = "bar.com"
	resource := constructDefaultResource()
	span := constructClientSpan(parentSpanID, spanName, ptrace.StatusCodeUnset, "OK", attributes)

	segment, _ := MakeSegment(span, resource, nil, false, nil, false)

	assert.NotNil(t, segment)
	assert.Equal(t, "bar.com", *segment.Name)
}

func TestClientSpanWithRpcHost(t *testing.T) {
	spanName := "GET /com.foo.AnimalService/GetCats"
	parentSpanID := newSegmentID()
	attributes := make(map[string]any)
	attributes["http.method"] = http.MethodGet
	attributes["http.scheme"] = "https"
	attributes["net.peer.ip"] = "2607:f8b0:4000:80c::2004"
	attributes["net.peer.port"] = "9443"
	attributes["http.target"] = "/com.foo.AnimalService/GetCats"
	attributes["rpc.service"] = "com.foo.AnimalService"
	attributes["net.peer.name"] = "bar.com"
	resource := constructDefaultResource()
	span := constructClientSpan(parentSpanID, spanName, ptrace.StatusCodeUnset, "OK", attributes)

	segment, _ := MakeSegment(span, resource, nil, false, nil, false)

	assert.NotNil(t, segment)
	assert.Equal(t, "com.foo.AnimalService", *segment.Name)
}

func TestSpanWithInvalidTraceId(t *testing.T) {
	spanName := "platformapi.widgets.searchWidgets"
	attributes := make(map[string]any)
	attributes["http.method"] = http.MethodGet
	attributes["http.scheme"] = "ipv6"
	attributes["net.peer.ip"] = "2607:f8b0:4000:80c::2004"
	attributes["net.peer.port"] = "9443"
	attributes["http.target"] = spanName
	resource := constructDefaultResource()
	span := constructClientSpan(pcommon.NewSpanIDEmpty(), spanName, ptrace.StatusCodeUnset, "OK", attributes)
	timeEvents := constructTimedEventsWithSentMessageEvent(span.StartTimestamp())
	timeEvents.CopyTo(span.Events())
	traceID := span.TraceID()
	traceID[0] = 0x11
	span.SetTraceID(traceID)

	_, err := MakeSegmentDocumentString(span, resource, nil, false, nil, false)

	assert.Error(t, err)
}

func TestSpanWithExpiredTraceId(t *testing.T) {
	// First Build expired TraceId
	const maxAge = 60 * 60 * 24 * 30
	ExpiredEpoch := time.Now().Unix() - maxAge - 1

	tempTraceID := newTraceID()
	binary.BigEndian.PutUint32(tempTraceID[0:4], uint32(ExpiredEpoch))

	_, err := convertToAmazonTraceID(tempTraceID, false)
	assert.Error(t, err)
}

func TestSpanWithInvalidTraceIdWithoutTimestampValidation(t *testing.T) {
	spanName := "ABC.payment"
	parentSpanID := newSegmentID()
	user := "testingT"
	attributes := make(map[string]any)
	attributes["http.method"] = http.MethodPost
	attributes["http.scheme"] = "https"
	attributes["http.host"] = "payment.amazonaws.com"
	attributes["http.target"] = "/"
	attributes["rpc.service"] = "ABC"
	attributes[awsRemoteService] = "ProducerService"

	resource := constructDefaultResource()
	span := constructProducerSpan(parentSpanID, spanName, 0, "OK", attributes)
	traceID := span.TraceID()
	traceID[0] = 0x11
	span.SetTraceID(traceID)

	segment, err := MakeSegment(span, resource, nil, false, nil, true)
	require.NoError(t, err)
	assert.Equal(t, "ProducerService", *segment.Name)
	assert.Equal(t, "subsegment", *segment.Type)

	jsonStr, err := MakeSegmentDocumentString(span, resource, nil, false, nil, true)

	require.NoError(t, err)
	assert.NotNil(t, jsonStr)
	assert.Contains(t, jsonStr, "ProducerService")
	assert.NotContains(t, jsonStr, user)
	assert.NotContains(t, jsonStr, "user")
}

func TestSpanWithExpiredTraceIdWithoutTimestampValidation(t *testing.T) {
	// First Build expired TraceId
	const maxAge = 60 * 60 * 24 * 30
	ExpiredEpoch := time.Now().Unix() - maxAge - 1

	tempTraceID := newTraceID()
	binary.BigEndian.PutUint32(tempTraceID[0:4], uint32(ExpiredEpoch))

	amazonTraceID, err := convertToAmazonTraceID(tempTraceID, true)
	assert.NoError(t, err)
	expectedTraceID := "1-" + fmt.Sprintf("%x", tempTraceID[0:4]) + "-" + fmt.Sprintf("%x", tempTraceID[4:16])
	assert.Equal(t, expectedTraceID, amazonTraceID)
}

func TestFixSegmentName(t *testing.T) {
	validName := "EP @ test_15.testing-d\u00F6main.org#GO"
	fixedName := fixSegmentName(validName)
	assert.Equal(t, validName, fixedName)
	invalidName := "<subDomain>.example.com,1413"
	fixedName = fixSegmentName(invalidName)
	assert.Equal(t, "subDomain.example.com1413", fixedName)
	fullyInvalidName := "<>"
	fixedName = fixSegmentName(fullyInvalidName)
	assert.Equal(t, defaultSegmentName, fixedName)
}

func TestFixAnnotationKey(t *testing.T) {
	setAllowDot(t, false)

	validKey := "Key_1"
	fixedKey := fixAnnotationKey(validKey)
	assert.Equal(t, validKey, fixedKey)
	validDotKey := "Key.1"
	fixedDotKey := fixAnnotationKey(validDotKey)
	assert.Equal(t, "Key_1", fixedDotKey)
	invalidKey := "Key@1"
	fixedKey = fixAnnotationKey(invalidKey)
	assert.Equal(t, "Key_1", fixedKey)
}

func TestFixAnnotationKeyWithAllowDot(t *testing.T) {
	setAllowDot(t, true)

	validKey := "Key_1"
	fixedKey := fixAnnotationKey(validKey)
	assert.Equal(t, validKey, fixedKey)
	validDotKey := "Key.1"
	fixedDotKey := fixAnnotationKey(validDotKey)
	assert.Equal(t, validDotKey, fixedDotKey)
	invalidKey := "Key@1"
	fixedKey = fixAnnotationKey(invalidKey)
	assert.Equal(t, "Key_1", fixedKey)
}

func TestServerSpanWithNilAttributes(t *testing.T) {
	spanName := "/api/locations"
	parentSpanID := newSegmentID()
	attributes := make(map[string]any)
	resource := constructDefaultResource()
	span := constructServerSpan(parentSpanID, spanName, ptrace.StatusCodeError, "OK", attributes)
	timeEvents := constructTimedEventsWithSentMessageEvent(span.StartTimestamp())
	timeEvents.CopyTo(span.Events())
	pcommon.NewMap().CopyTo(span.Attributes())

	segment, _ := MakeSegment(span, resource, nil, false, nil, false)

	assert.NotNil(t, segment)
	assert.NotNil(t, segment.Cause)
	assert.Equal(t, "signup_aggregator", *segment.Name)
	assert.True(t, *segment.Fault)
}

func TestSpanWithAttributesDefaultNotIndexed(t *testing.T) {
	spanName := "/api/locations"
	parentSpanID := newSegmentID()
	attributes := make(map[string]any)
	attributes["attr1@1"] = "val1"
	attributes["attr2@2"] = "val2"
	resource := constructDefaultResource()
	span := constructServerSpan(parentSpanID, spanName, ptrace.StatusCodeError, "OK", attributes)

	segment, _ := MakeSegment(span, resource, nil, false, nil, false)

	assert.NotNil(t, segment)
	assert.Empty(t, segment.Annotations)
	assert.Equal(t, "val1", segment.Metadata["default"]["attr1@1"])
	assert.Equal(t, "val2", segment.Metadata["default"]["attr2@2"])
	assert.Equal(t, "string", segment.Metadata["default"]["otel.resource.string.key"])
	assert.Equal(t, int64(10), segment.Metadata["default"]["otel.resource.int.key"])
	assert.Equal(t, 5.0, segment.Metadata["default"]["otel.resource.double.key"])
	assert.Equal(t, true, segment.Metadata["default"]["otel.resource.bool.key"])
	expectedMap := make(map[string]any)
	expectedMap["key1"] = int64(1)
	expectedMap["key2"] = "value"
	assert.Equal(t, expectedMap, segment.Metadata["default"]["otel.resource.map.key"])
	expectedArr := []any{"foo", "bar"}
	assert.Equal(t, expectedArr, segment.Metadata["default"]["otel.resource.array.key"])
}

func TestSpanWithResourceNotStoredIfSubsegment(t *testing.T) {
	spanName := "/api/locations"
	parentSpanID := newSegmentID()
	attributes := make(map[string]any)
	attributes["attr1@1"] = "val1"
	attributes["attr2@2"] = "val2"
	resource := constructDefaultResource()
	span := constructClientSpan(parentSpanID, spanName, ptrace.StatusCodeError, "ERROR", attributes)

	segment, _ := MakeSegment(span, resource, nil, false, nil, false)

	assert.NotNil(t, segment)
	assert.Empty(t, segment.Annotations)
	assert.Equal(t, "val1", segment.Metadata["default"]["attr1@1"])
	assert.Equal(t, "val2", segment.Metadata["default"]["attr2@2"])
	assert.Nil(t, segment.Metadata["default"]["otel.resource.string.key"])
	assert.Nil(t, segment.Metadata["default"]["otel.resource.int.key"])
	assert.Nil(t, segment.Metadata["default"]["otel.resource.double.key"])
	assert.Nil(t, segment.Metadata["default"]["otel.resource.bool.key"])
	assert.Nil(t, segment.Metadata["default"]["otel.resource.map.key"])
	assert.Nil(t, segment.Metadata["default"]["otel.resource.array.key"])
}

func TestSpanWithAttributesPartlyIndexed(t *testing.T) {
	spanName := "/api/locations"
	parentSpanID := newSegmentID()
	attributes := make(map[string]any)
	attributes["attr1@1"] = "val1"
	attributes["attr2@2"] = "val2"
	resource := constructDefaultResource()
	span := constructServerSpan(parentSpanID, spanName, ptrace.StatusCodeError, "OK", attributes)

	segment, _ := MakeSegment(span, resource, []string{"attr1@1", "not_exist"}, false, nil, false)

	assert.NotNil(t, segment)
	assert.Len(t, segment.Annotations, 1)
	assert.Equal(t, "val1", segment.Annotations["attr1_1"])
	assert.Equal(t, "val2", segment.Metadata["default"]["attr2@2"])
}

func TestSpanWithAnnotationsAttribute(t *testing.T) {
	spanName := "/api/locations"
	parentSpanID := newSegmentID()
	attributes := make(map[string]any)
	attributes["attr1@1"] = "val1"
	attributes["attr2@2"] = "val2"
	attributes[awsxray.AWSXraySegmentAnnotationsAttribute] = []string{"attr2@2", "not_exist"}
	resource := constructDefaultResource()
	span := constructServerSpan(parentSpanID, spanName, ptrace.StatusCodeError, "OK", attributes)

	segment, _ := MakeSegment(span, resource, nil, false, nil, false)

	assert.NotNil(t, segment)
	assert.Len(t, segment.Annotations, 1)
	assert.Equal(t, "val2", segment.Annotations["attr2_2"])
	assert.Equal(t, "val1", segment.Metadata["default"]["attr1@1"])
}

func TestSpanWithAttributesAllIndexed(t *testing.T) {
	spanName := "/api/locations"
	parentSpanID := newSegmentID()
	attributes := make(map[string]any)
	attributes["attr1@1"] = "val1"
	attributes["attr2@2"] = "val2"
	resource := constructDefaultResource()
	span := constructServerSpan(parentSpanID, spanName, ptrace.StatusCodeOk, "OK", attributes)

	segment, _ := MakeSegment(span, resource, []string{"attr1@1", "not_exist"}, true, nil, false)

	assert.NotNil(t, segment)
	assert.Equal(t, "val1", segment.Annotations["attr1_1"])
	assert.Equal(t, "val2", segment.Annotations["attr2_2"])
}

func TestSpanWithAttributesSegmentMetadata(t *testing.T) {
	spanName := "/api/locations"
	parentSpanID := newSegmentID()
	attributes := make(map[string]any)
	attributes["attr1@1"] = "val1"
	attributes[awsxray.AWSXraySegmentMetadataAttributePrefix+"default"] = "{\"custom_key\": \"custom_value\"}"
	attributes[awsxray.AWSXraySegmentMetadataAttributePrefix+"http"] = "{\"connection\":{\"reused\":false,\"was_idle\":false}}"
	attributes[awsxray.AWSXraySegmentMetadataAttributePrefix+"non-xray-sdk"] = "retain-value"
	resource := constructDefaultResource()
	span := constructServerSpan(parentSpanID, spanName, ptrace.StatusCodeError, "OK", attributes)

	segment, _ := MakeSegment(span, resource, nil, false, nil, false)

	assert.NotNil(t, segment)
	assert.Empty(t, segment.Annotations)
	assert.Len(t, segment.Metadata, 2)
	assert.Equal(t, "val1", segment.Metadata["default"]["attr1@1"])
	assert.Equal(t, "custom_value", segment.Metadata["default"]["custom_key"])
	assert.Equal(t, "retain-value", segment.Metadata["default"][awsxray.AWSXraySegmentMetadataAttributePrefix+"non-xray-sdk"])
	assert.Nil(t, segment.Metadata["default"][awsxray.AWSXraySegmentMetadataAttributePrefix+"default"])
	assert.Nil(t, segment.Metadata["default"][awsxray.AWSXraySegmentMetadataAttributePrefix+"http"])
	assert.Equal(t, map[string]any{
		"reused":   false,
		"was_idle": false,
	}, segment.Metadata["http"]["connection"])
}

func TestResourceAttributesCanBeIndexed(t *testing.T) {
	setAllowDot(t, false)

	spanName := "/api/locations"
	parentSpanID := newSegmentID()
	attributes := make(map[string]any)
	resource := constructDefaultResource()
	span := constructServerSpan(parentSpanID, spanName, ptrace.StatusCodeError, "OK", attributes)
	segment, _ := MakeSegment(span, resource, []string{
		"otel.resource.string.key",
		"otel.resource.int.key",
		"otel.resource.double.key",
		"otel.resource.bool.key",
		"otel.resource.map.key",
		"otel.resource.array.key",
	}, false, nil, false)

	assert.NotNil(t, segment)
	assert.Len(t, segment.Annotations, 4)
	assert.Equal(t, "string", segment.Annotations["otel_resource_string_key"])
	assert.Equal(t, int64(10), segment.Annotations["otel_resource_int_key"])
	assert.Equal(t, 5.0, segment.Annotations["otel_resource_double_key"])
	assert.Equal(t, true, segment.Annotations["otel_resource_bool_key"])
	expectedMap := make(map[string]any)
	expectedMap["key1"] = int64(1)
	expectedMap["key2"] = "value"
	// Maps and arrays are not supported for annotations so still in metadata.
	assert.Equal(t, expectedMap, segment.Metadata["default"]["otel.resource.map.key"])
	expectedArr := []any{"foo", "bar"}
	assert.Equal(t, expectedArr, segment.Metadata["default"]["otel.resource.array.key"])
}

func TestResourceAttributesCanBeIndexedWithAllowDot(t *testing.T) {
	setAllowDot(t, true)

	spanName := "/api/locations"
	parentSpanID := newSegmentID()
	attributes := make(map[string]any)
	resource := constructDefaultResource()
	span := constructServerSpan(parentSpanID, spanName, ptrace.StatusCodeError, "OK", attributes)
	segment, _ := MakeSegment(span, resource, []string{
		"otel.resource.string.key",
		"otel.resource.int.key",
		"otel.resource.double.key",
		"otel.resource.bool.key",
		"otel.resource.map.key",
		"otel.resource.array.key",
	}, false, nil, false)

	assert.NotNil(t, segment)
	assert.Len(t, segment.Annotations, 4)
	assert.Equal(t, "string", segment.Annotations["otel.resource.string.key"])
	assert.Equal(t, int64(10), segment.Annotations["otel.resource.int.key"])
	assert.Equal(t, 5.0, segment.Annotations["otel.resource.double.key"])
	assert.Equal(t, true, segment.Annotations["otel.resource.bool.key"])
	expectedMap := make(map[string]any)
	expectedMap["key1"] = int64(1)
	expectedMap["key2"] = "value"
	// Maps and arrays are not supported for annotations so still in metadata.
	assert.Equal(t, expectedMap, segment.Metadata["default"]["otel.resource.map.key"])
	expectedArr := []any{"foo", "bar"}
	assert.Equal(t, expectedArr, segment.Metadata["default"]["otel.resource.array.key"])
}

func TestResourceAttributesNotIndexedIfSubsegment(t *testing.T) {
	spanName := "/api/locations"
	parentSpanID := newSegmentID()
	attributes := make(map[string]any)
	resource := constructDefaultResource()
	span := constructClientSpan(parentSpanID, spanName, ptrace.StatusCodeError, "OK", attributes)

	segment, _ := MakeSegment(span, resource, []string{
		"otel.resource.string.key",
		"otel.resource.int.key",
		"otel.resource.double.key",
		"otel.resource.bool.key",
		"otel.resource.map.key",
		"otel.resource.array.key",
	}, false, nil, false)

	assert.NotNil(t, segment)
	assert.Empty(t, segment.Annotations)
	assert.Empty(t, segment.Metadata)
}

func TestSpanWithSpecialAttributesAsListed(t *testing.T) {
	setAllowDot(t, false)

	spanName := "/api/locations"
	parentSpanID := newSegmentID()
	attributes := make(map[string]any)
	attributes[awsxray.AWSOperationAttribute] = "aws_operation_val"
	attributes["rpc.method"] = "rpc_method_val"
	resource := constructDefaultResource()
	span := constructServerSpan(parentSpanID, spanName, ptrace.StatusCodeError, "OK", attributes)

	segment, _ := MakeSegment(span, resource, []string{awsxray.AWSOperationAttribute, "rpc.method"}, false, nil, false)

	assert.NotNil(t, segment)
	assert.Len(t, segment.Annotations, 2)
	assert.Equal(t, "aws_operation_val", segment.Annotations["aws_operation"])
	assert.Equal(t, "rpc_method_val", segment.Annotations["rpc_method"])
}

func TestSpanWithSpecialAttributesAsListedWithAllowDot(t *testing.T) {
	setAllowDot(t, true)

	spanName := "/api/locations"
	parentSpanID := newSegmentID()
	attributes := make(map[string]any)
	attributes[awsxray.AWSOperationAttribute] = "aws_operation_val"
	attributes["rpc.method"] = "rpc_method_val"
	resource := constructDefaultResource()
	span := constructServerSpan(parentSpanID, spanName, ptrace.StatusCodeError, "OK", attributes)

	segment, _ := MakeSegment(span, resource, []string{awsxray.AWSOperationAttribute, "rpc.method"}, false, nil, false)

	assert.NotNil(t, segment)
	assert.Len(t, segment.Annotations, 2)
	assert.Equal(t, "aws_operation_val", segment.Annotations[awsxray.AWSOperationAttribute])
	assert.Equal(t, "rpc_method_val", segment.Annotations["rpc.method"])
}

func TestSpanWithSpecialAttributesAsListedAndIndexAll(t *testing.T) {
	setAllowDot(t, false)

	spanName := "/api/locations"
	parentSpanID := newSegmentID()
	attributes := make(map[string]any)
	attributes[awsxray.AWSOperationAttribute] = "aws_operation_val"
	attributes["rpc.method"] = "rpc_method_val"
	resource := constructDefaultResource()
	span := constructServerSpan(parentSpanID, spanName, ptrace.StatusCodeError, "OK", attributes)

	segment, _ := MakeSegment(span, resource, []string{awsxray.AWSOperationAttribute, "rpc.method"}, true, nil, false)

	assert.NotNil(t, segment)
	assert.Equal(t, "aws_operation_val", segment.Annotations["aws_operation"])
	assert.Equal(t, "rpc_method_val", segment.Annotations["rpc_method"])
}

func TestSpanWithSpecialAttributesAsListedAndIndexAllWithAllowDot(t *testing.T) {
	setAllowDot(t, true)

	spanName := "/api/locations"
	parentSpanID := newSegmentID()
	attributes := make(map[string]any)
	attributes[awsxray.AWSOperationAttribute] = "aws_operation_val"
	attributes["rpc.method"] = "rpc_method_val"
	resource := constructDefaultResource()
	span := constructServerSpan(parentSpanID, spanName, ptrace.StatusCodeError, "OK", attributes)

	segment, _ := MakeSegment(span, resource, []string{awsxray.AWSOperationAttribute, "rpc.method"}, true, nil, false)

	assert.NotNil(t, segment)
	assert.Equal(t, "aws_operation_val", segment.Annotations[awsxray.AWSOperationAttribute])
	assert.Equal(t, "rpc_method_val", segment.Annotations["rpc.method"])
}

func TestSpanWithSpecialAttributesNotListedAndIndexAll(t *testing.T) {
	spanName := "/api/locations"
	parentSpanID := newSegmentID()
	attributes := make(map[string]any)
	attributes[awsxray.AWSOperationAttribute] = "val1"
	attributes["rpc.method"] = "val2"
	resource := constructDefaultResource()
	span := constructServerSpan(parentSpanID, spanName, ptrace.StatusCodeError, "OK", attributes)

	segment, _ := MakeSegment(span, resource, nil, true, nil, false)

	assert.NotNil(t, segment)
	assert.Nil(t, segment.Annotations["aws_operation"])
	assert.Nil(t, segment.Annotations["rpc_method"])
}

func TestOriginNotAws(t *testing.T) {
	spanName := "/test"
	parentSpanID := newSegmentID()
	attributes := make(map[string]any)
	resource := pcommon.NewResource()
	attrs := resource.Attributes()
	attrs.PutStr("cloud.provider", "gcp")
	attrs.PutStr("host.id", "instance-123")
	span := constructServerSpan(parentSpanID, spanName, ptrace.StatusCodeError, "OK", attributes)

	segment, _ := MakeSegment(span, resource, []string{}, false, nil, false)

	assert.NotNil(t, segment)
	assert.Nil(t, segment.Origin)
}

func TestOriginEc2(t *testing.T) {
	spanName := "/test"
	parentSpanID := newSegmentID()
	attributes := make(map[string]any)
	resource := pcommon.NewResource()
	attrs := resource.Attributes()
	attrs.PutStr("cloud.provider", "aws")
	attrs.PutStr("cloud.platform", "aws_ec2")
	attrs.PutStr("host.id", "instance-123")
	span := constructServerSpan(parentSpanID, spanName, ptrace.StatusCodeError, "OK", attributes)

	segment, _ := MakeSegment(span, resource, []string{}, false, nil, false)

	assert.NotNil(t, segment)
	assert.Equal(t, OriginEC2, *segment.Origin)
}

func TestOriginEcs(t *testing.T) {
	spanName := "/test"
	parentSpanID := newSegmentID()
	attributes := make(map[string]any)
	resource := pcommon.NewResource()
	attrs := resource.Attributes()
	attrs.PutStr("cloud.provider", "aws")
	attrs.PutStr("cloud.platform", "aws_ecs")
	attrs.PutStr("host.id", "instance-123")
	attrs.PutStr("container.name", "container-123")
	span := constructServerSpan(parentSpanID, spanName, ptrace.StatusCodeError, "OK", attributes)

	segment, _ := MakeSegment(span, resource, []string{}, false, nil, false)

	assert.NotNil(t, segment)
	assert.Equal(t, OriginECS, *segment.Origin)
}

func TestOriginEcsEc2(t *testing.T) {
	spanName := "/test"
	parentSpanID := newSegmentID()
	attributes := make(map[string]any)
	resource := pcommon.NewResource()
	attrs := resource.Attributes()
	attrs.PutStr("cloud.provider", "aws")
	attrs.PutStr("cloud.platform", "aws_ecs")
	attrs.PutStr("aws.ecs.launchtype", "ec2")
	attrs.PutStr("host.id", "instance-123")
	attrs.PutStr("container.name", "container-123")
	span := constructServerSpan(parentSpanID, spanName, ptrace.StatusCodeError, "OK", attributes)

	segment, _ := MakeSegment(span, resource, []string{}, false, nil, false)

	assert.NotNil(t, segment)
	assert.Equal(t, OriginECSEC2, *segment.Origin)
}

func TestOriginEcsFargate(t *testing.T) {
	spanName := "/test"
	parentSpanID := newSegmentID()
	attributes := make(map[string]any)
	resource := pcommon.NewResource()
	attrs := resource.Attributes()
	attrs.PutStr("cloud.provider", "aws")
	attrs.PutStr("cloud.platform", "aws_ecs")
	attrs.PutStr("aws.ecs.launchtype", "fargate")
	attrs.PutStr("host.id", "instance-123")
	attrs.PutStr("container.name", "container-123")
	span := constructServerSpan(parentSpanID, spanName, ptrace.StatusCodeError, "OK", attributes)

	segment, _ := MakeSegment(span, resource, []string{}, false, nil, false)

	assert.NotNil(t, segment)
	assert.Equal(t, OriginECSFargate, *segment.Origin)
}

func TestOriginEb(t *testing.T) {
	spanName := "/test"
	parentSpanID := newSegmentID()
	attributes := make(map[string]any)
	resource := pcommon.NewResource()
	attrs := resource.Attributes()
	attrs.PutStr("cloud.provider", "aws")
	attrs.PutStr("cloud.platform", "aws_elastic_beanstalk")
	attrs.PutStr("host.id", "instance-123")
	attrs.PutStr("container.name", "container-123")
	attrs.PutStr("service.instance.id", "service-123")
	span := constructServerSpan(parentSpanID, spanName, ptrace.StatusCodeError, "OK", attributes)

	segment, _ := MakeSegment(span, resource, []string{}, false, nil, false)

	assert.NotNil(t, segment)
	assert.Equal(t, OriginEB, *segment.Origin)
}

func TestOriginEks(t *testing.T) {
	instanceID := "i-00f7c0bcb26da2a99"
	containerName := "signup_aggregator-x82ufje83"
	containerID := "0123456789A"
	spanName := "/test"
	parentSpanID := newSegmentID()
	attributes := make(map[string]any)
	resource := pcommon.NewResource()
	attrs := resource.Attributes()
	attrs.PutStr("cloud.provider", "aws")
	attrs.PutStr("cloud.platform", "aws_eks")
	attrs.PutStr("cloud.account.id", "123456789")
	attrs.PutStr("cloud.availability_zone", "us-east-1c")
	attrs.PutStr("container.image.name", "otel/signupaggregator")
	attrs.PutEmptySlice("container.image.tags").AppendEmpty().SetStr("v1")
	attrs.PutStr("k8s.cluster.name", "production")
	attrs.PutStr("k8s.namespace.name", "default")
	attrs.PutStr("k8s.deployment.name", "signup_aggregator")
	attrs.PutStr("k8s.pod.name", "my-deployment-65dcf7d447-ddjnl")
	attrs.PutStr("container.name", containerName)
	attrs.PutStr("container.id", containerID)
	attrs.PutStr("host.id", instanceID)
	attrs.PutStr("host.type", "m5.xlarge")
	span := constructServerSpan(parentSpanID, spanName, ptrace.StatusCodeError, "OK", attributes)

	segment, _ := MakeSegment(span, resource, []string{}, false, nil, false)

	assert.NotNil(t, segment)
	assert.Equal(t, OriginEKS, *segment.Origin)
}

func TestOriginAppRunner(t *testing.T) {
	spanName := "/test"
	parentSpanID := newSegmentID()
	attributes := make(map[string]any)
	resource := pcommon.NewResource()
	attrs := resource.Attributes()
	attrs.PutStr("cloud.provider", "aws")
	attrs.PutStr("cloud.platform", "aws_app_runner")
	span := constructServerSpan(parentSpanID, spanName, ptrace.StatusCodeError, "OK", attributes)

	segment, _ := MakeSegment(span, resource, []string{}, false, nil, false)

	assert.NotNil(t, segment)
	assert.Equal(t, OriginAppRunner, *segment.Origin)
}

func TestOriginBlank(t *testing.T) {
	spanName := "/test"
	parentSpanID := newSegmentID()
	attributes := make(map[string]any)
	resource := pcommon.NewResource()
	attrs := resource.Attributes()
	attrs.PutStr("cloud.provider", "aws")
	span := constructServerSpan(parentSpanID, spanName, ptrace.StatusCodeError, "OK", attributes)

	segment, _ := MakeSegment(span, resource, []string{}, false, nil, false)

	assert.NotNil(t, segment)
	assert.Nil(t, segment.Origin)
}

func TestOriginPrefersInfraService(t *testing.T) {
	spanName := "/test"
	parentSpanID := newSegmentID()
	attributes := make(map[string]any)
	resource := pcommon.NewResource()
	attrs := resource.Attributes()
	attrs.PutStr("cloud.provider", "aws")
	attrs.PutStr("cloud.platform", "aws_ec2")
	attrs.PutStr("k8s.cluster.name", "cluster-123")
	attrs.PutStr("host.id", "instance-123")
	attrs.PutStr("container.name", "container-123")
	attrs.PutStr("service.instance.id", "service-123")
	span := constructServerSpan(parentSpanID, spanName, ptrace.StatusCodeError, "OK", attributes)

	segment, _ := MakeSegment(span, resource, []string{}, false, nil, false)

	assert.NotNil(t, segment)
	assert.Equal(t, OriginEC2, *segment.Origin)
}

func TestFilteredAttributesMetadata(t *testing.T) {
	spanName := "/test"
	parentSpanID := newSegmentID()
	attributes := make(map[string]any)
	resource := pcommon.NewResource()

	span := constructServerSpan(parentSpanID, spanName, ptrace.StatusCodeError, "OK", attributes)

	attrs := span.Attributes()
	attrs.PutStr("string_value", "value")
	attrs.PutInt("int_value", 123)
	attrs.PutDouble("float_value", 456.78)
	attrs.PutBool("bool_value", false)
	attrs.PutEmpty("null_value")

	arrayValue := attrs.PutEmptySlice("array_value")
	arrayValue.AppendEmpty().SetInt(12)
	arrayValue.AppendEmpty().SetInt(34)
	arrayValue.AppendEmpty().SetInt(56)

	mapValue := attrs.PutEmptyMap("map_value")
	mapValue.PutDouble("value1", -987.65)
	mapValue.PutBool("value2", true)

	segment, _ := MakeSegment(span, resource, []string{}, false, nil, false)

	assert.NotNil(t, segment)
	assert.Nil(t, segment.Metadata["default"]["null_value"])
	assert.Equal(t, "value", segment.Metadata["default"]["string_value"])
	assert.Equal(t, int64(123), segment.Metadata["default"]["int_value"])
	assert.Equal(t, 456.78, segment.Metadata["default"]["float_value"])
	assert.Equal(t, false, segment.Metadata["default"]["bool_value"])
	assert.Equal(t, []any{int64(12), int64(34), int64(56)}, segment.Metadata["default"]["array_value"])
	assert.Equal(t, map[string]any{
		"value1": -987.65,
		"value2": true,
	}, segment.Metadata["default"]["map_value"])
}

func TestSpanWithSingleDynamoDBTableHasTableName(t *testing.T) {
	spanName := "/api/locations"
	parentSpanID := newSegmentID()
	attributes := make(map[string]any)
	attributes["aws.dynamodb.table_names"] = []string{"table1"}
	resource := constructDefaultResource()
	span := constructServerSpan(parentSpanID, spanName, ptrace.StatusCodeError, "OK", attributes)

	segment, _ := MakeSegment(span, resource, nil, false, nil, false)

	assert.NotNil(t, segment)
	assert.Equal(t, "table1", *segment.AWS.TableName)
	assert.Nil(t, segment.AWS.TableNames)
	assert.Equal(t, []any{"table1"}, segment.Metadata["default"]["aws.dynamodb.table_names"])
}

func TestSpanWithMultipleDynamoDBTablesHasTableNames(t *testing.T) {
	spanName := "/api/locations"
	parentSpanID := newSegmentID()
	attributes := make(map[string]any)
	attributes["aws.dynamodb.table_names"] = []string{"table1", "table2"}
	resource := constructDefaultResource()
	span := constructServerSpan(parentSpanID, spanName, ptrace.StatusCodeError, "OK", attributes)

	segment, _ := MakeSegment(span, resource, nil, false, nil, false)

	assert.NotNil(t, segment)
	assert.Nil(t, segment.AWS.TableName)
	assert.Equal(t, []string{"table1", "table2"}, segment.AWS.TableNames)
	assert.Equal(t, []any{"table1", "table2"}, segment.Metadata["default"]["aws.dynamodb.table_names"])
}

func TestSegmentWithLogGroupsFromConfig(t *testing.T) {
	spanName := "/api/locations"
	parentSpanID := newSegmentID()
	attributes := make(map[string]any)
	resource := constructDefaultResource()
	span := constructServerSpan(parentSpanID, spanName, ptrace.StatusCodeError, "OK", attributes)
	timeEvents := constructTimedEventsWithSentMessageEvent(span.StartTimestamp())
	timeEvents.CopyTo(span.Events())
	pcommon.NewMap().CopyTo(span.Attributes())

	segment, _ := MakeSegment(span, resource, nil, false, []string{"my-logGroup-1"}, false)

	cwl := []awsxray.LogGroupMetadata{{
		LogGroup: awsxray.String("my-logGroup-1"),
	}}

	assert.Equal(t, cwl, segment.AWS.CWLogs)
}

func TestSegmentWith2LogGroupsFromConfig(t *testing.T) {
	spanName := "/api/locations"
	parentSpanID := newSegmentID()
	attributes := make(map[string]any)
	resource := constructDefaultResource()
	span := constructServerSpan(parentSpanID, spanName, ptrace.StatusCodeError, "OK", attributes)
	timeEvents := constructTimedEventsWithSentMessageEvent(span.StartTimestamp())
	timeEvents.CopyTo(span.Events())
	pcommon.NewMap().CopyTo(span.Attributes())

	segment, _ := MakeSegment(span, resource, nil, false, []string{"my-logGroup-1", "my-logGroup-2"}, false)

	cwl := []awsxray.LogGroupMetadata{{
		LogGroup: awsxray.String("my-logGroup-1"),
	}, {
		LogGroup: awsxray.String("my-logGroup-2"),
	}}

	assert.Equal(t, cwl, segment.AWS.CWLogs)
}

func TestClientSpanWithAwsRemoteServiceName(t *testing.T) {
	spanName := "ABC.payment"
	parentSpanID := newSegmentID()
	user := "testingT"
	attributes := make(map[string]any)
	attributes["http.method"] = http.MethodPost
	attributes["http.scheme"] = "https"
	attributes["http.host"] = "payment.amazonaws.com"
	attributes["http.target"] = "/"
	attributes["rpc.service"] = "ABC"
	attributes[awsRemoteService] = "PaymentService"

	resource := constructDefaultResource()
	span := constructClientSpan(parentSpanID, spanName, 0, "OK", attributes)

	segment, _ := MakeSegment(span, resource, nil, false, nil, false)
	assert.Equal(t, "PaymentService", *segment.Name)
	assert.Equal(t, "subsegment", *segment.Type)

	jsonStr, err := MakeSegmentDocumentString(span, resource, nil, false, nil, false)

	assert.NotNil(t, jsonStr)
	assert.NoError(t, err)
	assert.Contains(t, jsonStr, "PaymentService")
	assert.NotContains(t, jsonStr, user)
	assert.NotContains(t, jsonStr, "user")
}

func TestAwsSdkSpanWithDeprecatedAwsRemoteServiceName(t *testing.T) {
	spanName := "DynamoDB.PutItem"
	parentSpanID := newSegmentID()
	user := "testingT"
	attributes := make(map[string]any)
	attributes["rpc.system"] = "aws-api"
	attributes["http.method"] = http.MethodPost
	attributes["http.scheme"] = "https"
	attributes["rpc.service"] = "DynamoDb"
	attributes[awsRemoteService] = "AWS.SDK.DynamoDb"

	resource := constructDefaultResource()
	span := constructClientSpan(parentSpanID, spanName, 0, "OK", attributes)

	segment, _ := MakeSegment(span, resource, nil, false, nil, false)
	assert.Equal(t, "DynamoDb", *segment.Name)
	assert.Equal(t, "subsegment", *segment.Type)

	jsonStr, err := MakeSegmentDocumentString(span, resource, nil, false, nil, false)

	assert.NotNil(t, jsonStr)
	assert.NoError(t, err)
	assert.Contains(t, jsonStr, "DynamoDb")
	assert.NotContains(t, jsonStr, "DynamoDb.PutItem")
	assert.NotContains(t, jsonStr, user)
	assert.NotContains(t, jsonStr, "user")
}

func TestAwsSdkSpanWithAwsRemoteServiceName(t *testing.T) {
	spanName := "DynamoDB.PutItem"
	parentSpanID := newSegmentID()
	user := "testingT"
	attributes := make(map[string]any)
	attributes["rpc.system"] = "aws-api"
	attributes["http.method"] = http.MethodPost
	attributes["http.scheme"] = "https"
	attributes["rpc.service"] = "DynamoDb"
	attributes[awsRemoteService] = "AWS::DynamoDB"

	resource := constructDefaultResource()
	span := constructClientSpan(parentSpanID, spanName, 0, "OK", attributes)

	segment, _ := MakeSegment(span, resource, nil, false, nil, false)
	assert.Equal(t, "DynamoDB", *segment.Name)
	assert.Equal(t, "subsegment", *segment.Type)

	jsonStr, err := MakeSegmentDocumentString(span, resource, nil, false, nil, false)

	assert.NotNil(t, jsonStr)
	assert.NoError(t, err)
	assert.Contains(t, jsonStr, "DynamoDb")
	assert.NotContains(t, jsonStr, "DynamoDb.PutItem")
	assert.NotContains(t, jsonStr, user)
	assert.NotContains(t, jsonStr, "user")
}

func TestProducerSpanWithAwsRemoteServiceName(t *testing.T) {
	spanName := "ABC.payment"
	parentSpanID := newSegmentID()
	user := "testingT"
	attributes := make(map[string]any)
	attributes["http.method"] = http.MethodPost
	attributes["http.scheme"] = "https"
	attributes["http.host"] = "payment.amazonaws.com"
	attributes["http.target"] = "/"
	attributes["rpc.service"] = "ABC"
	attributes[awsRemoteService] = "ProducerService"

	resource := constructDefaultResource()
	span := constructProducerSpan(parentSpanID, spanName, 0, "OK", attributes)

	segment, _ := MakeSegment(span, resource, nil, false, nil, false)
	assert.Equal(t, "ProducerService", *segment.Name)
	assert.Equal(t, "subsegment", *segment.Type)
	assert.Equal(t, "remote", *segment.Namespace)

	jsonStr, err := MakeSegmentDocumentString(span, resource, nil, false, nil, false)

	assert.NotNil(t, jsonStr)
	assert.NoError(t, err)
	assert.Contains(t, jsonStr, "ProducerService")
	assert.NotContains(t, jsonStr, user)
	assert.NotContains(t, jsonStr, "user")
}

func TestProducerSpanNonAwsRemoteServiceName(t *testing.T) {
	spanName := "my-topic send"
	parentSpanID := newSegmentID()
	attributes := make(map[string]any)
	attributes["peer.service"] = "ProducerService"
	resource := constructDefaultResource()
	span := constructProducerSpan(parentSpanID, spanName, ptrace.StatusCodeOk, "OK", attributes)

	segment, _ := MakeSegment(span, resource, nil, false, nil, false)

	assert.NotNil(t, segment)
	assert.Equal(t, "ProducerService", *segment.Name)
	assert.Equal(t, "subsegment", *segment.Type)
	assert.Equal(t, "remote", *segment.Namespace)
}

func TestConsumerSpanWithAwsRemoteServiceName(t *testing.T) {
	spanName := "ABC.payment"
	parentSpanID := newSegmentID()
	user := "testingT"
	attributes := getBasicAttributes()
	attributes[awsRemoteService] = "ConsumerService"

	resource := constructDefaultResource()
	span := constructConsumerSpan(parentSpanID, spanName, 0, "Ok", attributes)

	jsonStr, err := MakeSegmentDocumentString(span, resource, nil, false, nil, false)

	assert.NotNil(t, jsonStr)
	assert.NoError(t, err)
	assert.Contains(t, jsonStr, "ConsumerService")
	assert.NotContains(t, jsonStr, user)
	assert.NotContains(t, jsonStr, "user")
}

func TestServerSpanWithAwsLocalServiceName(t *testing.T) {
	spanName := "ABC.payment"
	parentSpanID := newSegmentID()
	user := "testingT"
	attributes := make(map[string]any)
	attributes["http.method"] = http.MethodPost
	attributes["http.scheme"] = "https"
	attributes["http.host"] = "payment.amazonaws.com"
	attributes["http.target"] = "/"
	attributes["rpc.service"] = "ABC"
	attributes[awsLocalService] = "PaymentLocalService"
	attributes[awsRemoteService] = "PaymentService"

	resource := constructDefaultResource()
	span := constructServerSpan(parentSpanID, spanName, 0, "OK", attributes)

	segment, _ := MakeSegment(span, resource, nil, false, nil, false)
	assert.Equal(t, "PaymentLocalService", *segment.Name)

	jsonStr, err := MakeSegmentDocumentString(span, resource, nil, false, nil, false)

	assert.NotNil(t, jsonStr)
	assert.NoError(t, err)
	assert.Contains(t, jsonStr, "PaymentLocalService")
	assert.NotContains(t, jsonStr, user)
	assert.NotContains(t, jsonStr, "user")
}

func validateLocalRootDependencySubsegment(t *testing.T, segment *awsxray.Segment, span ptrace.Span, parentID string) {
	tempTraceID := span.TraceID()
	expectedTraceID := "1-" + fmt.Sprintf("%x", tempTraceID[0:4]) + "-" + fmt.Sprintf("%x", tempTraceID[4:16])

	assert.Equal(t, "subsegment", *segment.Type)
	assert.Equal(t, "myRemoteService", *segment.Name)
	assert.Equal(t, span.SpanID().String(), *segment.ID)
	assert.Equal(t, parentID, *segment.ParentID)
	assert.Equal(t, expectedTraceID, *segment.TraceID)
	assert.NotNil(t, segment.HTTP)
	assert.Equal(t, http.MethodPost, *segment.HTTP.Request.Method)
	assert.Len(t, segment.Annotations, 2)
	assert.Nil(t, segment.Annotations[awsRemoteService])
	assert.Nil(t, segment.Annotations[remoteTarget])
	assert.Equal(t, "myAnnotationValue", segment.Annotations["myAnnotationKey"])

	assert.Len(t, segment.Metadata["default"], 8)
	assert.Equal(t, "receive", segment.Metadata["default"]["messaging.operation"])
	assert.Equal(t, "LOCAL_ROOT", segment.Metadata["default"][awsSpanKind])
	assert.Equal(t, "myRemoteOperation", segment.Metadata["default"][awsRemoteOperation])
	assert.Equal(t, "myTarget", segment.Metadata["default"][remoteTarget])
	assert.Equal(t, "k8sRemoteNamespace", segment.Metadata["default"][k8sRemoteNamespace])
	assert.Equal(t, "myLocalService", segment.Metadata["default"][awsLocalService])
	assert.Equal(t, "awsLocalOperation", segment.Metadata["default"][awsLocalOperation])
	assert.Equal(t, "service.name=myTest", segment.Metadata["default"]["otel.resource.attributes"])

	assert.Equal(t, "MySDK", *segment.AWS.XRay.SDK)
	assert.Equal(t, "1.20.0", *segment.AWS.XRay.SDKVersion)
	assert.True(t, *segment.AWS.XRay.AutoInstrumentation)

	assert.Equal(t, "UpdateItem", *segment.AWS.Operation)
	assert.Equal(t, "AWSAccountAttribute", *segment.AWS.AccountID)
	assert.Equal(t, "AWSRegionAttribute", *segment.AWS.RemoteRegion)
	assert.Equal(t, "AWSRequestIDAttribute", *segment.AWS.RequestID)
	assert.Equal(t, "AWSQueueURLAttribute", *segment.AWS.QueueURL)
	assert.Equal(t, "TableName", *segment.AWS.TableName)

	assert.Equal(t, "remote", *segment.Namespace)
}

func validateLocalRootServiceSegment(t *testing.T, segment *awsxray.Segment, span ptrace.Span) {
	tempTraceID := span.TraceID()
	expectedTraceID := "1-" + fmt.Sprintf("%x", tempTraceID[0:4]) + "-" + fmt.Sprintf("%x", tempTraceID[4:16])

	assert.Nil(t, segment.Type)
	assert.Equal(t, "myLocalService", *segment.Name)
	assert.Equal(t, expectedTraceID, *segment.TraceID)
	assert.Nil(t, segment.HTTP)
	assert.Len(t, segment.Annotations, 1)
	assert.Equal(t, "myAnnotationValue", segment.Annotations["myAnnotationKey"])
	assert.Len(t, segment.Metadata["default"], 1)
	assert.Equal(t, "service.name=myTest", segment.Metadata["default"]["otel.resource.attributes"])
	assert.Equal(t, "MySDK", *segment.AWS.XRay.SDK)
	assert.Equal(t, "1.20.0", *segment.AWS.XRay.SDKVersion)
	assert.True(t, *segment.AWS.XRay.AutoInstrumentation)
	assert.Nil(t, segment.AWS.Operation)
	assert.Nil(t, segment.AWS.AccountID)
	assert.Nil(t, segment.AWS.RemoteRegion)
	assert.Nil(t, segment.AWS.RequestID)
	assert.Nil(t, segment.AWS.QueueURL)
	assert.Nil(t, segment.AWS.TableName)
	assert.Nil(t, segment.Namespace)

	assert.Nil(t, segment.Namespace)
}

func validateLocalRootSegmentTypeDependencySubsegment(t *testing.T, segment *awsxray.Segment, span ptrace.Span, parentID string) {
	tempTraceID := span.TraceID()
	expectedTraceID := "1-" + fmt.Sprintf("%x", tempTraceID[0:4]) + "-" + fmt.Sprintf("%x", tempTraceID[4:16])

	assert.Equal(t, "subsegment", *segment.Type)
	assert.Equal(t, "myRemoteService", *segment.Name)
	assert.Equal(t, span.SpanID().String(), *segment.ID)
	assert.Equal(t, parentID, *segment.ParentID)
	assert.Equal(t, expectedTraceID, *segment.TraceID)
	assert.NotNil(t, segment.HTTP)
	assert.Equal(t, "POST", *segment.HTTP.Request.Method)
	assert.Len(t, segment.Annotations, 2)
	assert.Nil(t, segment.Annotations[awsRemoteService])
	assert.Nil(t, segment.Annotations[remoteTarget])
	assert.Equal(t, "myAnnotationValue", segment.Annotations["myAnnotationKey"])

	assert.Len(t, segment.Metadata["default"], 30)
	assert.Equal(t, "receive", segment.Metadata["default"]["messaging.operation"])
	assert.Equal(t, "LOCAL_ROOT", segment.Metadata["default"][awsSpanKind])
	assert.Equal(t, "myRemoteOperation", segment.Metadata["default"][awsRemoteOperation])
	assert.Equal(t, "myTarget", segment.Metadata["default"][remoteTarget])
	assert.Equal(t, "k8sRemoteNamespace", segment.Metadata["default"][k8sRemoteNamespace])
	assert.Equal(t, "myLocalService", segment.Metadata["default"][awsLocalService])
	assert.Equal(t, "awsLocalOperation", segment.Metadata["default"][awsLocalOperation])
	assert.Equal(t, "service.name=myTest", segment.Metadata["default"]["otel.resource.attributes"])

	assert.Equal(t, "MySDK", *segment.AWS.XRay.SDK)
	assert.Equal(t, "1.20.0", *segment.AWS.XRay.SDKVersion)
	assert.True(t, *segment.AWS.XRay.AutoInstrumentation)

	assert.Equal(t, "UpdateItem", *segment.AWS.Operation)
	assert.Equal(t, "AWSAccountAttribute", *segment.AWS.AccountID)
	assert.Equal(t, "AWSRegionAttribute", *segment.AWS.RemoteRegion)
	assert.Equal(t, "AWSRequestIDAttribute", *segment.AWS.RequestID)
	assert.Equal(t, "AWSQueueURLAttribute", *segment.AWS.QueueURL)
	assert.Equal(t, "TableName", *segment.AWS.TableName)

	assert.Equal(t, "remote", *segment.Namespace)
}

func validateLocalRootSegmentTypeServiceSegment(t *testing.T, segment *awsxray.Segment, span ptrace.Span) {
	tempTraceID := span.TraceID()
	expectedTraceID := "1-" + fmt.Sprintf("%x", tempTraceID[0:4]) + "-" + fmt.Sprintf("%x", tempTraceID[4:16])

	assert.Nil(t, segment.Type)
	assert.Equal(t, "myLocalService", *segment.Name)
	assert.Equal(t, expectedTraceID, *segment.TraceID)
	assert.Nil(t, segment.HTTP)
	assert.Len(t, segment.Annotations, 1)
	assert.Equal(t, "myAnnotationValue", segment.Annotations["myAnnotationKey"])
	assert.Len(t, segment.Metadata["default"], 23)
	assert.Equal(t, "service.name=myTest", segment.Metadata["default"]["otel.resource.attributes"])
	assert.Equal(t, "MySDK", *segment.AWS.XRay.SDK)
	assert.Equal(t, "1.20.0", *segment.AWS.XRay.SDKVersion)
	assert.True(t, *segment.AWS.XRay.AutoInstrumentation)
	assert.Nil(t, segment.AWS.Operation)
	assert.Nil(t, segment.AWS.AccountID)
	assert.Nil(t, segment.AWS.RemoteRegion)
	assert.Nil(t, segment.AWS.RequestID)
	assert.Nil(t, segment.AWS.QueueURL)
	assert.Nil(t, segment.AWS.TableName)
	assert.Nil(t, segment.Namespace)

	assert.Nil(t, segment.Namespace)
}

func getBasicAttributes() map[string]any {
	attributes := make(map[string]any)

	attributes["http.method"] = http.MethodPost
	attributes["messaging.operation"] = "receive"

	attributes["otel.resource.attributes"] = "service.name=myTest"

	attributes[awsSpanKind] = "LOCAL_ROOT"
	attributes[awsRemoteService] = "myRemoteService"
	attributes[awsRemoteOperation] = "myRemoteOperation"
	attributes[remoteTarget] = "myTarget"
	attributes[k8sRemoteNamespace] = "k8sRemoteNamespace"
	attributes[awsLocalService] = "myLocalService"
	attributes[awsLocalOperation] = "awsLocalOperation"

	attributes["myAnnotationKey"] = "myAnnotationValue"

	attributes[awsxray.AWSOperationAttribute] = "UpdateItem"
	attributes[awsxray.AWSAccountAttribute] = "AWSAccountAttribute"
	attributes[awsxray.AWSRegionAttribute] = "AWSRegionAttribute"
	attributes[awsxray.AWSRequestIDAttribute] = "AWSRequestIDAttribute"
	attributes[awsxray.AWSQueueURLAttribute] = "AWSQueueURLAttribute"
	attributes[awsxray.AWSTableNameAttribute] = "TableName"

	return attributes
}

func getBasicResource() pcommon.Resource {
	resource := constructDefaultResource()

	resource.Attributes().PutStr("telemetry.sdk.name", "MySDK")
	resource.Attributes().PutStr("telemetry.sdk.version", "1.20.0")
	resource.Attributes().PutStr("telemetry.auto.version", "1.2.3")

	return resource
}

func addSpanLink(span ptrace.Span) {
	spanLink := span.Links().AppendEmpty()
	spanLink.SetTraceID(newTraceID())
	spanLink.SetSpanID(newSegmentID())
}

func TestLocalRootConsumer(t *testing.T) {
	setAllowDot(t, false)

	spanName := "destination operation"
	resource := getBasicResource()
	parentSpanID := newSegmentID()

	attributes := getBasicAttributes()

	span := constructConsumerSpan(parentSpanID, spanName, 200, "OK", attributes)

	addSpanLink(span)

	segments, err := MakeSegmentsFromSpan(span, resource, []string{awsRemoteService, "myAnnotationKey"}, false, nil, false)

	assert.NotNil(t, segments)
	assert.Len(t, segments, 2)
	assert.NoError(t, err)

	validateLocalRootSegmentTypeDependencySubsegment(t, segments[0], span, *segments[1].ID)
	assert.Nil(t, segments[0].Links)

	validateLocalRootSegmentTypeServiceSegment(t, segments[1], span)
	assert.Len(t, segments[1].Links, 1)

	// Checks these values are the same for both
	assert.Equal(t, segments[0].StartTime, segments[1].StartTime)
	assert.Equal(t, segments[0].EndTime, segments[1].EndTime)

	// Check that segment EndTime matches span's EndTime
	expectedEndTime := float64(span.EndTimestamp()) / float64(time.Second)
	assert.Equal(t, expectedEndTime, *segments[0].EndTime)
	assert.Equal(t, expectedEndTime, *segments[1].EndTime)
}

// TestLocalRootConsumerUsesResourceServiceName verifies that when a local root
// Consumer span does not carry the aws.local.service attribute, the X-Ray
// service segment falls back to resource.service.name rather than using the
// span (operation) name.
func TestLocalRootConsumerUsesResourceServiceName(t *testing.T) {
	setAllowDot(t, false)

	spanName := "destination operation"
	resource := getBasicResource() // has service.name = "signup_aggregator"
	parentSpanID := newSegmentID()

	attributes := getBasicAttributes()
	delete(attributes, awsLocalService) // remove aws.local.service to trigger fallback

	span := constructConsumerSpan(parentSpanID, spanName, 200, "OK", attributes)

	segments, err := MakeSegmentsFromSpan(span, resource, []string{awsRemoteService, "myAnnotationKey"}, false, nil, false)

	assert.NotNil(t, segments)
	assert.Len(t, segments, 2)
	assert.NoError(t, err)

	serviceSegment := segments[1]
	// Service segment must use the resource service name, not the span (operation) name.
	assert.Equal(t, "signup_aggregator", *serviceSegment.Name)
	assert.Nil(t, serviceSegment.Type)
}

func TestNonLocalRootConsumerProcess(t *testing.T) {
	spanName := "destination operation"
	resource := getBasicResource()
	parentSpanID := newSegmentID()

	attributes := getBasicAttributes()
	delete(attributes, awsRemoteService)
	delete(attributes, awsRemoteOperation)
	attributes[awsSpanKind] = "Consumer"

	span := constructConsumerSpan(parentSpanID, spanName, 200, "OK", attributes)

	addSpanLink(span)

	segments, err := MakeSegmentsFromSpan(span, resource, []string{awsRemoteService, "myAnnotationKey"}, false, nil, false)

	assert.NotNil(t, segments)
	assert.Len(t, segments, 1)
	assert.NoError(t, err)

	tempTraceID := span.TraceID()
	expectedTraceID := "1-" + fmt.Sprintf("%x", tempTraceID[0:4]) + "-" + fmt.Sprintf("%x", tempTraceID[4:16])

	// Validate segment 1 (dependency subsegment)
	assert.Nil(t, segments[0].Type)
	assert.Equal(t, "destination operation", *segments[0].Name)
	assert.NotEqual(t, parentSpanID.String(), *segments[0].ID)
	assert.Equal(t, span.SpanID().String(), *segments[0].ID)
	assert.Len(t, segments[0].Links, 1)
	assert.Equal(t, expectedTraceID, *segments[0].TraceID)
	assert.NotNil(t, segments[0].HTTP)
	assert.Equal(t, http.MethodPost, *segments[0].HTTP.Request.Method)
	assert.Len(t, segments[0].Annotations, 1)
	assert.Equal(t, "myAnnotationValue", segments[0].Annotations["myAnnotationKey"])
	assert.Len(t, segments[0].Metadata["default"], 29)
	assert.Equal(t, "Consumer", segments[0].Metadata["default"][awsSpanKind])
	assert.Equal(t, "myLocalService", segments[0].Metadata["default"][awsLocalService])
	assert.Equal(t, "receive", segments[0].Metadata["default"]["messaging.operation"])
	assert.Equal(t, "service.name=myTest", segments[0].Metadata["default"]["otel.resource.attributes"])
	assert.Equal(t, "MySDK", *segments[0].AWS.XRay.SDK)
	assert.Equal(t, "1.20.0", *segments[0].AWS.XRay.SDKVersion)
	assert.True(t, *segments[0].AWS.XRay.AutoInstrumentation)
	assert.Equal(t, "UpdateItem", *segments[0].AWS.Operation)
	assert.Nil(t, segments[0].Namespace)
}

func TestLocalRootConsumerAWSNamespace(t *testing.T) {
	spanName := "destination receive"
	resource := getBasicResource()
	parentSpanID := newSegmentID()

	attributes := getBasicAttributes()
	attributes["rpc.system"] = "aws-api"

	span := constructConsumerSpan(parentSpanID, spanName, 200, "OK", attributes)

	spanLink := span.Links().AppendEmpty()
	spanLink.SetTraceID(newTraceID())
	spanLink.SetSpanID(newSegmentID())

	segments, err := MakeSegmentsFromSpan(span, resource, []string{awsRemoteService, "myAnnotationKey"}, false, nil, false)

	assert.NotNil(t, segments)
	assert.Len(t, segments, 2)
	assert.NoError(t, err)

	// Ensure that AWS namespace is not overwritten to remote
	assert.Equal(t, "aws", *segments[0].Namespace)
}

func TestLocalRootClient(t *testing.T) {
	setAllowDot(t, false)

	spanName := "SQS Get"
	resource := getBasicResource()
	parentSpanID := newSegmentID()

	attributes := getBasicAttributes()

	span := constructClientSpan(parentSpanID, spanName, 200, "OK", attributes)

	spanLink := span.Links().AppendEmpty()
	spanLink.SetTraceID(newTraceID())
	spanLink.SetSpanID(newSegmentID())

	segments, err := MakeSegmentsFromSpan(span, resource, []string{awsRemoteService, "myAnnotationKey"}, false, nil, false)

	assert.NotNil(t, segments)
	assert.Len(t, segments, 2)
	assert.NoError(t, err)

	validateLocalRootDependencySubsegment(t, segments[0], span, *segments[1].ID)
	assert.Len(t, segments[0].Links, 1)

	validateLocalRootServiceSegment(t, segments[1], span)
	assert.Nil(t, segments[1].Links)

	// Checks these values are the same for both
	assert.Equal(t, segments[0].StartTime, segments[1].StartTime)
	assert.Equal(t, segments[0].EndTime, segments[1].EndTime)
}

func TestLocalRootClientAwsServiceMetrics(t *testing.T) {
	spanName := "SQS ReceiveMessage"
	resource := getBasicResource()

	parentSpanID := newSegmentID()

	attributes := getBasicAttributes()
	attributes[awsSpanKind] = "LOCAL_ROOT"
	attributes["rpc.system"] = "aws-api"
	attributes["http.method"] = http.MethodPost
	attributes["http.scheme"] = "https"
	attributes["rpc.service"] = "SQS"
	attributes[awsRemoteService] = "AWS.SDK.SQS"

	span := constructClientSpan(parentSpanID, spanName, 200, "OK", attributes)

	spanLink := span.Links().AppendEmpty()
	spanLink.SetTraceID(newTraceID())
	spanLink.SetSpanID(newSegmentID())

	segments, err := MakeSegmentsFromSpan(span, resource, []string{awsRemoteService, "myAnnotationKey"}, false, nil, false)

	assert.NotNil(t, segments)
	assert.Len(t, segments, 2)
	assert.NoError(t, err)

	subsegment := segments[0]

	assert.Equal(t, "subsegment", *subsegment.Type)
	assert.Equal(t, "SQS", *subsegment.Name)
	assert.Equal(t, "aws", *subsegment.Namespace)
}

func TestLocalRootProducer(t *testing.T) {
	setAllowDot(t, false)

	spanName := "destination operation"
	resource := getBasicResource()
	parentSpanID := newSegmentID()

	attributes := getBasicAttributes()

	span := constructProducerSpan(parentSpanID, spanName, 200, "Ok", attributes)

	addSpanLink(span)

	segments, err := MakeSegmentsFromSpan(span, resource, []string{awsRemoteService, "myAnnotationKey"}, false, nil, false)

	assert.NotNil(t, segments)
	assert.Len(t, segments, 2)
	assert.NoError(t, err)

	validateLocalRootDependencySubsegment(t, segments[0], span, *segments[1].ID)
	assert.Len(t, segments[0].Links, 1)

	validateLocalRootServiceSegment(t, segments[1], span)
	assert.Nil(t, segments[1].Links)

	// Checks these values are the same for both
	assert.Equal(t, segments[0].StartTime, segments[1].StartTime)
	assert.Equal(t, segments[0].EndTime, segments[1].EndTime)
}

func validateLocalRootWithoutDependency(t *testing.T, segment *awsxray.Segment, span ptrace.Span) {
	tempTraceID := span.TraceID()
	expectedTraceID := "1-" + fmt.Sprintf("%x", tempTraceID[0:4]) + "-" + fmt.Sprintf("%x", tempTraceID[4:16])

	// Validate segment
	assert.Nil(t, segment.Type)
	assert.Equal(t, "myLocalService", *segment.Name)
	assert.Equal(t, span.ParentSpanID().String(), *segment.ParentID)
	assert.Len(t, segment.Links, 1)
	assert.Equal(t, expectedTraceID, *segment.TraceID)
	assert.Equal(t, http.MethodPost, *segment.HTTP.Request.Method)
	assert.Len(t, segment.Annotations, 2)
	assert.Equal(t, "myRemoteService", segment.Annotations["aws_remote_service"])
	assert.Equal(t, "myAnnotationValue", segment.Annotations["myAnnotationKey"])

	numberOfMetadataKeys := 8

	if span.Kind() == ptrace.SpanKindServer {
		numberOfMetadataKeys = 30
	}

	assert.Len(t, segment.Metadata["default"], numberOfMetadataKeys)
	assert.Equal(t, "receive", segment.Metadata["default"]["messaging.operation"])
	assert.Equal(t, "LOCAL_ROOT", segment.Metadata["default"][awsSpanKind])
	assert.Equal(t, "myRemoteOperation", segment.Metadata["default"][awsRemoteOperation])
	assert.Equal(t, "myTarget", segment.Metadata["default"][remoteTarget])
	assert.Equal(t, "k8sRemoteNamespace", segment.Metadata["default"][k8sRemoteNamespace])
	assert.Equal(t, "myLocalService", segment.Metadata["default"][awsLocalService])
	assert.Equal(t, "awsLocalOperation", segment.Metadata["default"][awsLocalOperation])
	assert.Equal(t, "service.name=myTest", segment.Metadata["default"]["otel.resource.attributes"])

	assert.Equal(t, "service.name=myTest", segment.Metadata["default"]["otel.resource.attributes"])
	assert.Equal(t, "MySDK", *segment.AWS.XRay.SDK)
	assert.Equal(t, "1.20.0", *segment.AWS.XRay.SDKVersion)
	assert.True(t, *segment.AWS.XRay.AutoInstrumentation)

	assert.Equal(t, "UpdateItem", *segment.AWS.Operation)
	assert.Equal(t, "AWSAccountAttribute", *segment.AWS.AccountID)
	assert.Equal(t, "AWSRegionAttribute", *segment.AWS.RemoteRegion)
	assert.Equal(t, "AWSRequestIDAttribute", *segment.AWS.RequestID)
	assert.Equal(t, "AWSQueueURLAttribute", *segment.AWS.QueueURL)
	assert.Equal(t, "TableName", *segment.AWS.TableName)

	assert.Nil(t, segment.Namespace)
}

func TestLocalRootServer(t *testing.T) {
	setAllowDot(t, false)

	spanName := "MyService"
	resource := getBasicResource()
	parentSpanID := newSegmentID()

	attributes := getBasicAttributes()

	span := constructServerSpan(parentSpanID, spanName, 200, "OK", attributes)

	addSpanLink(span)

	segments, err := MakeSegmentsFromSpan(span, resource, []string{awsRemoteService, "myAnnotationKey"}, false, nil, false)

	assert.NotNil(t, segments)
	assert.Len(t, segments, 1)
	assert.NoError(t, err)

	validateLocalRootWithoutDependency(t, segments[0], span)
}

func TestLocalRootInternal(t *testing.T) {
	setAllowDot(t, false)

	spanName := "MyInternalService"
	resource := getBasicResource()
	parentSpanID := newSegmentID()

	attributes := getBasicAttributes()

	span := constructInternalSpan(parentSpanID, spanName, 200, "OK", attributes)

	addSpanLink(span)

	segments, err := MakeSegmentsFromSpan(span, resource, []string{awsRemoteService, "myAnnotationKey"}, false, nil, false)

	assert.NotNil(t, segments)
	assert.Len(t, segments, 1)
	assert.NoError(t, err)

	validateLocalRootWithoutDependency(t, segments[0], span)
}

func TestNotLocalRootInternal(t *testing.T) {
	spanName := "MyService"
	resource := getBasicResource()
	parentSpanID := newSegmentID()

	attributes := getBasicAttributes()
	attributes[awsSpanKind] = "Internal"

	span := constructInternalSpan(parentSpanID, spanName, 200, "OK", attributes)

	addSpanLink(span)

	segments, err := MakeSegmentsFromSpan(span, resource, []string{awsRemoteService, "myAnnotationKey"}, false, nil, false)

	assert.NotNil(t, segments)
	assert.Len(t, segments, 1)
	assert.NoError(t, err)

	// Validate segment
	assert.Equal(t, "subsegment", *segments[0].Type)
	assert.Nil(t, segments[0].Namespace)
	assert.Equal(t, "MyService", *segments[0].Name)
}

func TestNotLocalRootConsumer(t *testing.T) {
	spanName := "MyService"
	resource := getBasicResource()
	parentSpanID := newSegmentID()

	attributes := getBasicAttributes()
	attributes[awsSpanKind] = "Consumer"

	span := constructConsumerSpan(parentSpanID, spanName, 200, "OK", attributes)

	addSpanLink(span)

	segments, err := MakeSegmentsFromSpan(span, resource, []string{awsRemoteService, "myAnnotationKey"}, false, nil, false)

	assert.NotNil(t, segments)
	assert.Len(t, segments, 1)
	assert.NoError(t, err)

	// Validate segment
	assert.Nil(t, segments[0].Type)
	assert.Nil(t, segments[0].Namespace)
	assert.Equal(t, "myRemoteService", *segments[0].Name)
}

func TestNotLocalRootClient(t *testing.T) {
	spanName := "MyService"
	resource := getBasicResource()
	parentSpanID := newSegmentID()

	attributes := getBasicAttributes()
	attributes[awsSpanKind] = "Client"

	span := constructClientSpan(parentSpanID, spanName, 200, "OK", attributes)

	addSpanLink(span)

	segments, err := MakeSegmentsFromSpan(span, resource, []string{awsRemoteService, "myAnnotationKey"}, false, nil, false)

	assert.NotNil(t, segments)
	assert.Len(t, segments, 1)
	assert.NoError(t, err)

	// Validate segment
	assert.Equal(t, "subsegment", *segments[0].Type)
	assert.Equal(t, "remote", *segments[0].Namespace)
	assert.Equal(t, "myRemoteService", *segments[0].Name)
}

func TestNotLocalRootProducer(t *testing.T) {
	spanName := "MyService"
	resource := getBasicResource()
	parentSpanID := newSegmentID()

	attributes := getBasicAttributes()
	attributes[awsSpanKind] = "Producer"

	span := constructProducerSpan(parentSpanID, spanName, 200, "OK", attributes)

	addSpanLink(span)

	segments, err := MakeSegmentsFromSpan(span, resource, []string{awsRemoteService, "myAnnotationKey"}, false, nil, false)

	assert.NotNil(t, segments)
	assert.Len(t, segments, 1)
	assert.NoError(t, err)

	// Validate segment
	assert.Equal(t, "subsegment", *segments[0].Type)
	assert.Equal(t, "remote", *segments[0].Namespace)
	assert.Equal(t, "myRemoteService", *segments[0].Name)
}

func TestNotLocalRootServer(t *testing.T) {
	spanName := "MyInternalService"
	resource := getBasicResource()
	parentSpanID := newSegmentID()

	attributes := getBasicAttributes()
	attributes[awsSpanKind] = "Server"
	delete(attributes, awsRemoteService)
	delete(attributes, awsRemoteOperation)

	span := constructServerSpan(parentSpanID, spanName, 200, "OK", attributes)

	addSpanLink(span)

	segments, err := MakeSegmentsFromSpan(span, resource, []string{awsRemoteService, "myAnnotationKey"}, false, nil, false)

	assert.NotNil(t, segments)
	assert.Len(t, segments, 1)
	assert.NoError(t, err)

	// Validate segment
	assert.Nil(t, segments[0].Type)
	assert.Nil(t, segments[0].Namespace)
	assert.Equal(t, "myLocalService", *segments[0].Name)
}

func constructClientSpan(parentSpanID pcommon.SpanID, name string, code ptrace.StatusCode, message string, attributes map[string]any) ptrace.Span {
	var (
		traceID        = newTraceID()
		spanID         = newSegmentID()
		endTime        = time.Now()
		startTime      = endTime.Add(-215 * time.Millisecond)
		spanAttributes = constructSpanAttributes(attributes)
	)

	span := ptrace.NewSpan()
	span.SetTraceID(traceID)
	span.SetSpanID(spanID)
	span.SetParentSpanID(parentSpanID)
	span.SetName(name)
	span.SetKind(ptrace.SpanKindClient)
	span.SetStartTimestamp(pcommon.NewTimestampFromTime(startTime))
	span.SetEndTimestamp(pcommon.NewTimestampFromTime(endTime))

	status := ptrace.NewStatus()
	status.SetCode(code)
	status.SetMessage(message)
	status.CopyTo(span.Status())

	spanAttributes.CopyTo(span.Attributes())
	return span
}

func constructServerSpan(parentSpanID pcommon.SpanID, name string, code ptrace.StatusCode, message string, attributes map[string]any) ptrace.Span {
	var (
		traceID        = newTraceID()
		spanID         = newSegmentID()
		endTime        = time.Now()
		startTime      = endTime.Add(-215 * time.Millisecond)
		spanAttributes = constructSpanAttributes(attributes)
	)

	span := ptrace.NewSpan()
	span.SetTraceID(traceID)
	span.SetSpanID(spanID)
	span.SetParentSpanID(parentSpanID)
	span.SetName(name)
	span.SetKind(ptrace.SpanKindServer)
	span.SetStartTimestamp(pcommon.NewTimestampFromTime(startTime))
	span.SetEndTimestamp(pcommon.NewTimestampFromTime(endTime))

	status := ptrace.NewStatus()
	status.SetCode(code)
	status.SetMessage(message)
	status.CopyTo(span.Status())

	spanAttributes.CopyTo(span.Attributes())
	return span
}

func constructInternalSpan(parentSpanID pcommon.SpanID, name string, code ptrace.StatusCode, message string, attributes map[string]any) ptrace.Span {
	var (
		traceID        = newTraceID()
		spanID         = newSegmentID()
		endTime        = time.Now()
		startTime      = endTime.Add(-215 * time.Millisecond)
		spanAttributes = constructSpanAttributes(attributes)
	)

	span := ptrace.NewSpan()
	span.SetTraceID(traceID)
	span.SetSpanID(spanID)
	span.SetParentSpanID(parentSpanID)
	span.SetName(name)
	span.SetKind(ptrace.SpanKindInternal)
	span.SetStartTimestamp(pcommon.NewTimestampFromTime(startTime))
	span.SetEndTimestamp(pcommon.NewTimestampFromTime(endTime))

	status := ptrace.NewStatus()
	status.SetCode(code)
	status.SetMessage(message)
	status.CopyTo(span.Status())

	spanAttributes.CopyTo(span.Attributes())
	return span
}

func constructConsumerSpan(parentSpanID pcommon.SpanID, name string, code ptrace.StatusCode, message string, attributes map[string]any) ptrace.Span {
	var (
		traceID        = newTraceID()
		spanID         = newSegmentID()
		endTime        = time.Now()
		startTime      = endTime.Add(-215 * time.Millisecond)
		spanAttributes = constructSpanAttributes(attributes)
	)

	span := ptrace.NewSpan()
	span.SetTraceID(traceID)
	span.SetSpanID(spanID)
	span.SetParentSpanID(parentSpanID)
	span.SetName(name)
	span.SetKind(ptrace.SpanKindConsumer)
	span.SetStartTimestamp(pcommon.NewTimestampFromTime(startTime))
	span.SetEndTimestamp(pcommon.NewTimestampFromTime(endTime))

	status := ptrace.NewStatus()
	status.SetCode(code)
	status.SetMessage(message)
	status.CopyTo(span.Status())

	spanAttributes.CopyTo(span.Attributes())
	return span
}

func constructProducerSpan(parentSpanID pcommon.SpanID, name string, code ptrace.StatusCode, message string, attributes map[string]any) ptrace.Span {
	var (
		traceID        = newTraceID()
		spanID         = newSegmentID()
		endTime        = time.Now()
		startTime      = endTime.Add(-215 * time.Millisecond)
		spanAttributes = constructSpanAttributes(attributes)
	)

	span := ptrace.NewSpan()
	span.SetTraceID(traceID)
	span.SetSpanID(spanID)
	span.SetParentSpanID(parentSpanID)
	span.SetName(name)
	span.SetKind(ptrace.SpanKindProducer)
	span.SetStartTimestamp(pcommon.NewTimestampFromTime(startTime))
	span.SetEndTimestamp(pcommon.NewTimestampFromTime(endTime))

	status := ptrace.NewStatus()
	status.SetCode(code)
	status.SetMessage(message)
	status.CopyTo(span.Status())

	spanAttributes.CopyTo(span.Attributes())
	return span
}

func constructSpanAttributes(attributes map[string]any) pcommon.Map {
	attrs := pcommon.NewMap()
	for key, value := range attributes {
		switch cast := value.(type) {
		case int:
			attrs.PutInt(key, int64(cast))
		case int64:
			attrs.PutInt(key, cast)
		case bool:
			attrs.PutBool(key, cast)
		case []string:
			slice := attrs.PutEmptySlice(key)
			for _, v := range cast {
				slice.AppendEmpty().SetStr(v)
			}
		default:
			attrs.PutStr(key, fmt.Sprintf("%v", value))
		}
	}
	return attrs
}

func constructDefaultResource() pcommon.Resource {
	resource := pcommon.NewResource()
	attrs := resource.Attributes()
	attrs.PutStr("service.name", "signup_aggregator")
	attrs.PutStr("service.version", "semver:1.1.4")
	attrs.PutStr("container.name", "signup_aggregator")
	attrs.PutStr("container.image.name", "otel/signupaggregator")
	attrs.PutEmptySlice("container.image.tags").AppendEmpty().SetStr("v1")
	attrs.PutStr("k8s.cluster.name", "production")
	attrs.PutStr("k8s.namespace.name", "default")
	attrs.PutStr("k8s.deployment.name", "signup_aggregator")
	attrs.PutStr("k8s.pod.name", "signup_aggregator-x82ufje83")
	attrs.PutStr("cloud.provider", "aws")
	attrs.PutStr("cloud.account.id", "123456789")
	attrs.PutStr("cloud.region", "us-east-1")
	attrs.PutStr("cloud.availability_zone", "us-east-1c")
	attrs.PutStr(resourceStringKey, "string")
	attrs.PutInt(resourceIntKey, 10)
	attrs.PutDouble(resourceDoubleKey, 5.0)
	attrs.PutBool(resourceBoolKey, true)

	resourceMap := attrs.PutEmptyMap(resourceMapKey)
	resourceMap.PutInt("key1", 1)
	resourceMap.PutStr("key2", "value")

	resourceArray := attrs.PutEmptySlice(resourceArrayKey)
	resourceArray.AppendEmpty().SetStr("foo")
	resourceArray.AppendEmpty().SetStr("bar")
	return resource
}

func constructTimedEventsWithReceivedMessageEvent(tm pcommon.Timestamp) ptrace.SpanEventSlice {
	events := ptrace.NewSpanEventSlice()
	event := events.AppendEmpty()

	eventAttr := event.Attributes()
	eventAttr.PutStr("message.type", "RECEIVED")
	eventAttr.PutInt("messaging.message_id", 1)
	eventAttr.PutInt("messaging.message_payload_compressed_size_bytes", 6478)
	eventAttr.PutInt("messaging.message_payload_size_bytes", 12452)

	event.SetTimestamp(tm)
	event.SetDroppedAttributesCount(0)

	return events
}

func constructTimedEventsWithSentMessageEvent(tm pcommon.Timestamp) ptrace.SpanEventSlice {
	events := ptrace.NewSpanEventSlice()
	event := events.AppendEmpty()

	eventAttr := event.Attributes()
	eventAttr.PutStr("message.type", "SENT")
	eventAttr.PutInt("messaging.message_id", 1)
	eventAttr.PutInt("messaging.message_payload_size_bytes", 7480)

	event.SetTimestamp(tm)
	event.SetDroppedAttributesCount(0)

	return events
}

// newTraceID generates a new valid X-Ray TraceID
func TestSpanWithInProgressTrue(t *testing.T) {
	spanName := "/api/test"
	parentSpanID := newSegmentID()
	attributes := make(map[string]any)
	attributes[awsxray.AWSXRayInProgressAttribute] = true
	resource := constructDefaultResource()
	span := constructServerSpan(parentSpanID, spanName, ptrace.StatusCodeOk, "OK", attributes)

	segment, _ := MakeSegment(span, resource, nil, false, nil, false)

	assert.NotNil(t, segment)
	assert.NotNil(t, segment.InProgress)
	assert.True(t, *segment.InProgress)
	assert.Nil(t, segment.EndTime)
	assert.Nil(t, segment.Metadata["default"][awsxray.AWSXRayInProgressAttribute])
}

func TestSpanWithInProgressFalse(t *testing.T) {
	spanName := "/api/test"
	parentSpanID := newSegmentID()
	attributes := make(map[string]any)
	attributes[awsxray.AWSXRayInProgressAttribute] = false
	resource := constructDefaultResource()
	span := constructServerSpan(parentSpanID, spanName, ptrace.StatusCodeOk, "OK", attributes)

	segment, _ := MakeSegment(span, resource, nil, false, nil, false)

	assert.NotNil(t, segment)
	assert.Nil(t, segment.InProgress)
	assert.NotNil(t, segment.EndTime)
	assert.Empty(t, segment.Annotations)
	assert.Nil(t, segment.Metadata["default"][awsxray.AWSXRayInProgressAttribute])
}

func newTraceID() pcommon.TraceID {
	var r [16]byte
	epoch := time.Now().Unix()
	binary.BigEndian.PutUint32(r[0:4], uint32(epoch))
	_, err := rand.Read(r[4:])
	if err != nil {
		panic(err)
	}
	return r
}

func TestMakeSegmentDBNameFallsBackToV0ConnectionHost(t *testing.T) {
	enableGate(t, metadata.ExporterAwsxrayEmitV1DBConventionsFeatureGate)
	for testCaseName, tt := range map[string]struct {
		spanAttributes          map[string]any
		DontEmitV0DBConventions bool
		expectedSegmentName     string
	}{
		"connection_host_fallback":                        {spanAttributes: map[string]any{"db.namespace": "orders", "db.connection_string": "jdbc:postgresql://db.example.com:5432"}, expectedSegmentName: "orders@db.example.com"},
		"empty_namespace_uses_v0_name_and_v1_host":        {spanAttributes: map[string]any{"db.namespace": "", "db.name": "orders", "server.address": "db.example.com", "db.connection_string": "jdbc:postgresql://legacy.example.com:5432"}, expectedSegmentName: "orders@db.example.com"},
		"empty_namespace_does_not_produce_host_only_name": {spanAttributes: map[string]any{"db.namespace": "", "server.address": "db.example.com"}, expectedSegmentName: "FallbackService"},
		"v1_only_ignores_v0_connection":                   {DontEmitV0DBConventions: true, spanAttributes: map[string]any{"db.namespace": "orders", "db.connection_string": "jdbc:postgresql://legacy.example.com:5432"}, expectedSegmentName: "orders"},
	} {
		t.Run(testCaseName, func(t *testing.T) {
			if tt.DontEmitV0DBConventions {
				enableGate(t, metadata.ExporterAwsxrayDontEmitV0DBConventionsFeatureGate)
			}
			span := constructHTTPClientSpan(tt.spanAttributes)
			span.SetName("FallbackService")
			segment, err := MakeSegment(span, pcommon.NewResource(), nil, false, nil, false)
			require.NoError(t, err)
			assert.Equal(t, tt.expectedSegmentName, *segment.Name)
		})
	}
}

func TestMakeSegmentMixedRPCConventionsRespectFeatureGates(t *testing.T) {
	for testCaseName, mode := range map[string]struct {
		EmitV1RPCConventions     bool
		DontEmitV0RPCConventions bool
	}{
		"default":   {EmitV1RPCConventions: false, DontEmitV0RPCConventions: false},
		"v0_and_v1": {EmitV1RPCConventions: true, DontEmitV0RPCConventions: false},
		"v1_only":   {EmitV1RPCConventions: true, DontEmitV0RPCConventions: true},
	} {
		t.Run(testCaseName, func(t *testing.T) {
			if mode.EmitV1RPCConventions {
				enableGate(t, metadata.ExporterAwsxrayEmitV1RPCConventionsFeatureGate)
			}
			if mode.DontEmitV0RPCConventions {
				enableGate(t, metadata.ExporterAwsxrayDontEmitV0RPCConventionsFeatureGate)
			}
			for testCaseName, tt := range map[string]struct {
				reverse bool
			}{"forward": {}, "reverse": {reverse: true}} {
				t.Run(testCaseName, func(t *testing.T) {
					span := constructHTTPClientSpan(nil)
					putOrderedAttributes(span.Attributes(), map[string]any{
						"rpc.system": "aws-api", "rpc.service": "LegacyService", "rpc.system.name": "grpc",
						"rpc.method": "com.example.Inventory/GetItem", "rpc.response.status_code": "OK",
						"server.address": "rpc.example.com", "server.port": int64(50051),
					}, tt.reverse)
					segment, err := MakeSegment(span, pcommon.NewResource(), nil, false, nil, false)
					require.NoError(t, err)
					if !mode.EmitV1RPCConventions {
						assert.Equal(t, "LegacyService", *segment.Name)
						assert.Equal(t, "aws", *segment.Namespace)
						assert.NotContains(t, segment.Metadata["default"], "server.address")
						assert.NotContains(t, segment.Metadata["default"], "server.port")
					} else {
						assert.Equal(t, "com.example.Inventory", *segment.Name)
						assert.Equal(t, "remote", *segment.Namespace)
						// Shared network attributes are owned by the HTTP/network gate, not the RPC gate.
						assert.NotContains(t, segment.Metadata["default"], "server.address")
						assert.NotContains(t, segment.Metadata["default"], "server.port")
					}
					assert.Equal(t, "OK", segment.Metadata["default"]["rpc.response.status_code"])
				})
			}
		})
	}
}

func TestMakeSegmentRPCNamesRespectV1V0Gates(t *testing.T) {
	for testCaseName, tt := range map[string]struct {
		EmitV1RPCConventions, DontEmitV0RPCConventions bool
		spanAttributes                                 map[string]any
		expectedSegmentName                            string
	}{
		"default_peer_name":              {spanAttributes: map[string]any{"peer.service": "OldPeer", "service.peer.name": "NewPeer"}, expectedSegmentName: "OldPeer"},
		"v0_and_v1_peer_name":            {EmitV1RPCConventions: true, spanAttributes: map[string]any{"peer.service": "OldPeer", "service.peer.name": "NewPeer"}, expectedSegmentName: "NewPeer"},
		"v1_only_v0_peer_ignored":        {EmitV1RPCConventions: true, DontEmitV0RPCConventions: true, spanAttributes: map[string]any{"peer.service": "OldPeer"}, expectedSegmentName: "FallbackService"},
		"v1_only_v1_peer_name":           {EmitV1RPCConventions: true, DontEmitV0RPCConventions: true, spanAttributes: map[string]any{"service.peer.name": "NewPeer"}, expectedSegmentName: "NewPeer"},
		"v0_and_v1_v0_rpc_service":       {EmitV1RPCConventions: true, spanAttributes: map[string]any{"rpc.system": "grpc", "rpc.service": "LegacyService", "rpc.method": "GetItem"}, expectedSegmentName: "LegacyService"},
		"v1_only_v0_rpc_service_ignored": {EmitV1RPCConventions: true, DontEmitV0RPCConventions: true, spanAttributes: map[string]any{"rpc.system": "grpc", "rpc.service": "LegacyService", "rpc.method": "GetItem"}, expectedSegmentName: "FallbackService"},
		"v1_only_v1_rpc_service":         {EmitV1RPCConventions: true, DontEmitV0RPCConventions: true, spanAttributes: map[string]any{"rpc.system.name": "grpc", "rpc.method": "com.example.Inventory/GetItem"}, expectedSegmentName: "com.example.Inventory"},
	} {
		t.Run(testCaseName, func(t *testing.T) {
			if tt.EmitV1RPCConventions {
				enableGate(t, metadata.ExporterAwsxrayEmitV1RPCConventionsFeatureGate)
			}
			if tt.DontEmitV0RPCConventions {
				enableGate(t, metadata.ExporterAwsxrayDontEmitV0RPCConventionsFeatureGate)
			}
			span := constructHTTPClientSpan(tt.spanAttributes)
			span.SetName("FallbackService")
			segment, err := MakeSegment(span, pcommon.NewResource(), nil, false, nil, false)
			require.NoError(t, err)
			assert.Equal(t, tt.expectedSegmentName, *segment.Name)
			assert.Equal(t, "remote", *segment.Namespace)
		})
	}
}

func TestMakeSegmentAWSSDKConventionsRemainSupported(t *testing.T) {
	for testCaseName, mode := range map[string]struct {
		EmitV1RPCConventions     bool
		DontEmitV0RPCConventions bool
	}{
		"default":   {EmitV1RPCConventions: false, DontEmitV0RPCConventions: false},
		"v0_and_v1": {EmitV1RPCConventions: true, DontEmitV0RPCConventions: false},
		"v1_only":   {EmitV1RPCConventions: true, DontEmitV0RPCConventions: true},
	} {
		t.Run(testCaseName, func(t *testing.T) {
			if mode.EmitV1RPCConventions {
				enableGate(t, metadata.ExporterAwsxrayEmitV1RPCConventionsFeatureGate)
			}
			if mode.DontEmitV0RPCConventions {
				enableGate(t, metadata.ExporterAwsxrayDontEmitV0RPCConventionsFeatureGate)
			}
			for _, emptyMarker := range []bool{false, true} {
				t.Run(map[bool]string{false: "documented", true: "empty_new_system"}[emptyMarker], func(t *testing.T) {
					span := constructHTTPClientSpan(map[string]any{"rpc.system": "aws-api", "rpc.service": "DynamoDB", "rpc.method": "GetItem"})
					if emptyMarker {
						span.Attributes().PutStr("rpc.system.name", "")
					}
					segment, err := MakeSegment(span, pcommon.NewResource(), nil, false, nil, false)
					require.NoError(t, err)
					assert.Equal(t, "DynamoDB", *segment.Name)
					assert.Equal(t, "aws", *segment.Namespace)
					assert.Equal(t, "GetItem", *segment.AWS.Operation)
				})
			}
		})
	}
}

func TestMakeSegmentMigratedAWSSDKConventionsRespectRPCGate(t *testing.T) {
	for testCaseName, tt := range map[string]struct {
		EmitV1RPCConventions bool
		spanAWSOperation     string
	}{"default": {}, "opt_in": {EmitV1RPCConventions: true}, "explicit_operation": {EmitV1RPCConventions: true, spanAWSOperation: "PutItem"}} {
		t.Run(testCaseName, func(t *testing.T) {
			if tt.EmitV1RPCConventions {
				enableGate(t, metadata.ExporterAwsxrayEmitV1RPCConventionsFeatureGate)
			}
			span := constructHTTPClientSpan(map[string]any{"rpc.system.name": "aws-api", "rpc.method": "DynamoDB/GetItem"})
			span.SetName("FallbackService")
			if tt.spanAWSOperation != "" {
				span.Attributes().PutStr("aws.operation", tt.spanAWSOperation)
			}
			segment, err := MakeSegment(span, pcommon.NewResource(), nil, false, nil, false)
			require.NoError(t, err)
			if tt.EmitV1RPCConventions {
				assert.Equal(t, "DynamoDB", *segment.Name)
				assert.Equal(t, "aws", *segment.Namespace)
				if tt.spanAWSOperation == "" {
					assert.Equal(t, "GetItem", *segment.AWS.Operation)
				} else {
					assert.Equal(t, tt.spanAWSOperation, *segment.AWS.Operation)
				}
			} else {
				assert.Equal(t, "FallbackService", *segment.Name)
				assert.Equal(t, "remote", *segment.Namespace)
				assert.Equal(t, "DynamoDB/GetItem", *segment.AWS.Operation)
			}
		})
	}
}

func TestMakeSegmentHTTPNameAndURLUseSameHost(t *testing.T) {
	for testCaseName, tt := range map[string]struct {
		spanServerAddress, expectedSegmentName string
	}{"v1_host": {spanServerAddress: "new.example.com", expectedSegmentName: "new.example.com"}, "empty_v1_host": {expectedSegmentName: "old.example.com"}} {
		t.Run(testCaseName, func(t *testing.T) {
			enableGate(t, metadata.ExporterAwsxrayEmitV1HTTPNetworkConventionsFeatureGate)
			for _, spanKind := range []ptrace.SpanKind{ptrace.SpanKindClient, ptrace.SpanKindServer} {
				span := constructHTTPClientSpan(map[string]any{"http.request.method": "GET", "http.host": "old.example.com", "server.address": tt.spanServerAddress, "url.scheme": "https", "url.path": "/p"})
				span.SetKind(spanKind)
				segment, err := MakeSegment(span, pcommon.NewResource(), nil, false, nil, false)
				require.NoError(t, err)
				assert.Equal(t, tt.expectedSegmentName, *segment.Name)
				assert.Equal(t, "https://"+tt.expectedSegmentName+"/p", *segment.HTTP.Request.URL)
			}
		})
	}
}

func TestMakeSegmentSharedNetworkMetadataRequiresV1Gate(t *testing.T) {
	for testCaseName, mode := range map[string]struct {
		EmitV1HTTPNetworkConventions bool
	}{
		"v0":     {EmitV1HTTPNetworkConventions: false},
		"emitV1": {EmitV1HTTPNetworkConventions: true},
	} {
		t.Run(testCaseName, func(t *testing.T) {
			setGates(t, map[*featuregate.Gate]bool{
				metadata.ExporterAwsxrayEmitV1HTTPNetworkConventionsFeatureGate: mode.EmitV1HTTPNetworkConventions,
			})
			for _, indexAll := range []bool{false, true} {
				t.Run(map[bool]string{false: "metadata", true: "annotations"}[indexAll], func(t *testing.T) {
					span := constructHTTPClientSpan(map[string]any{"db.system": "postgresql", "db.name": "orders", "server.address": "db.example.com", "server.port": int64(5432), "net.peer.ip": "192.0.2.1"})
					segment, err := MakeSegment(span, pcommon.NewResource(), nil, indexAll, nil, false)
					require.NoError(t, err)
					for _, key := range []string{"server.address", "server.port", "net.peer.ip"} {
						switch {
						case !mode.EmitV1HTTPNetworkConventions:
							assert.NotContains(t, segment.Metadata["default"], key)
							assert.NotContains(t, segment.Annotations, fixAnnotationKey(key))
						case indexAll:
							assert.Contains(t, segment.Annotations, fixAnnotationKey(key))
						default:
							assert.Contains(t, segment.Metadata["default"], key)
						}
					}
				})
			}
		})
	}
}
