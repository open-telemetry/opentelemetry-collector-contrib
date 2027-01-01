// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package goldendataset

import (
	"crypto/rand"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/featuregate"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/ptrace"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/coreinternal/internal/metadata"
)

func TestGenerateParentSpan(t *testing.T) {
	random := rand.Reader
	traceID := generateTraceID(random)
	spanInputs := &PICTSpanInputs{
		Parent:     SpanParentRoot,
		Tracestate: TraceStateEmpty,
		Kind:       SpanKindServer,
		Attributes: SpanAttrHTTPServer,
		Events:     SpanChildCountTwo,
		Links:      SpanChildCountOne,
		Status:     SpanStatusOk,
	}
	span := ptrace.NewSpan()
	fillSpan(traceID, pcommon.SpanID([8]byte{}), "/gotest-parent", spanInputs, random, span)
	assert.Equal(t, traceID, span.TraceID())
	assert.True(t, span.ParentSpanID().IsEmpty())
	assert.Equal(t, 12, span.Attributes().Len())
	assert.Equal(t, ptrace.StatusCodeOk, span.Status().Code())
}

func TestGenerateChildSpan(t *testing.T) {
	random := rand.Reader
	traceID := generateTraceID(random)
	parentID := generateSpanID(random)
	spanInputs := &PICTSpanInputs{
		Parent:     SpanParentChild,
		Tracestate: TraceStateEmpty,
		Kind:       SpanKindClient,
		Attributes: SpanAttrDatabaseSQL,
		Events:     SpanChildCountEmpty,
		Links:      SpanChildCountEmpty,
		Status:     SpanStatusOk,
	}
	span := ptrace.NewSpan()
	fillSpan(traceID, parentID, "get_test_info", spanInputs, random, span)
	assert.Equal(t, traceID, span.TraceID())
	assert.Equal(t, parentID, span.ParentSpanID())
	assert.Equal(t, 11, span.Attributes().Len())
	assert.Equal(t, ptrace.StatusCodeOk, span.Status().Code())
}

func TestGenerateSpans(t *testing.T) {
	random := rand.Reader
	count1 := 16
	spans := ptrace.NewSpanSlice()
	err := appendSpans(count1, "testdata/generated_pict_pairs_spans.txt", random, spans)
	assert.NoError(t, err)
	assert.Equal(t, count1, spans.Len())

	count2 := 256
	spans = ptrace.NewSpanSlice()
	err = appendSpans(count2, "testdata/generated_pict_pairs_spans.txt", random, spans)
	assert.NoError(t, err)
	assert.Equal(t, count2, spans.Len())

	count3 := 118
	spans = ptrace.NewSpanSlice()
	err = appendSpans(count3, "testdata/generated_pict_pairs_spans.txt", random, spans)
	assert.NoError(t, err)
	assert.Equal(t, count3, spans.Len())
}

func TestHTTPV1Attributes(t *testing.T) {
	testCases := []struct {
		name            string
		appendAttrs     func(bool, pcommon.Map)
		expectedValues  map[string]any
		expectedPresent []string
	}{
		{
			name:        "faas_http",
			appendAttrs: appendFaaSHTTPAttributes,
			expectedValues: map[string]any{
				"http.response.status_code": int64(201),
				"network.protocol.name":     "http",
				"network.protocol.version":  "2",
			},
			expectedPresent: []string{"user_agent.original"},
		},
		{
			name:        "http_client",
			appendAttrs: appendHTTPClientAttributes,
			expectedValues: map[string]any{
				"http.response.status_code": int64(200),
			},
		},
		{
			name:        "http_server",
			appendAttrs: appendHTTPServerAttributes,
			expectedValues: map[string]any{
				"http.response.status_code": int64(201),
				"network.protocol.name":     "http",
				"network.protocol.version":  "2",
				"client.address":            "2001:506:71f0:16e::1",
			},
			expectedPresent: []string{"user_agent.original"},
		},
		{
			name:        "max_count_server",
			appendAttrs: appendMaxCountAttributes,
			expectedValues: map[string]any{
				"http.response.status_code": int64(201),
				"network.protocol.name":     "http",
				"network.protocol.version":  "2",
				"client.address":            "2600:1700:1f00:11c0:1ced:afa5:fd77:9d01",
			},
			expectedPresent: []string{"user_agent.original"},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			attrs := pcommon.NewMap()
			tc.appendAttrs(true, attrs)

			for _, k := range []string{"http.status_code", "http.user_agent", "http.flavor", "http.client_ip"} {
				_, ok := attrs.Get(k)
				assert.False(t, ok, "Expected attribute %s to be absent", k)
			}
			for _, k := range tc.expectedPresent {
				_, ok := attrs.Get(k)
				assert.True(t, ok, "Expected attribute %s to be present", k)
			}
			for k, want := range tc.expectedValues {
				v, ok := attrs.Get(k)
				if assert.True(t, ok, "Expected attribute %s to be present", k) {
					switch expected := want.(type) {
					case int64:
						assert.Equal(t, expected, v.Int(), "Unexpected value for attribute %s", k)
					case string:
						assert.Equal(t, expected, v.Str(), "Unexpected value for attribute %s", k)
					}
				}
			}
		})
	}
}

func TestMessagingV1DestinationNameAttribute(t *testing.T) {
	prevDontEmit := metadata.InternalCoreinternalGoldendatasetDontEmitV0MessagingConventionsFeatureGate.IsEnabled()
	prevEmitV1 := metadata.InternalCoreinternalGoldendatasetEmitV1MessagingConventionsFeatureGate.IsEnabled()
	require.NoError(t, featuregate.GlobalRegistry().Set(metadata.InternalCoreinternalGoldendatasetDontEmitV0MessagingConventionsFeatureGate.ID(), true))
	require.NoError(t, featuregate.GlobalRegistry().Set(metadata.InternalCoreinternalGoldendatasetEmitV1MessagingConventionsFeatureGate.ID(), true))
	t.Cleanup(func() {
		require.NoError(t, featuregate.GlobalRegistry().Set(metadata.InternalCoreinternalGoldendatasetDontEmitV0MessagingConventionsFeatureGate.ID(), prevDontEmit))
		require.NoError(t, featuregate.GlobalRegistry().Set(metadata.InternalCoreinternalGoldendatasetEmitV1MessagingConventionsFeatureGate.ID(), prevEmitV1))
	})

	span := ptrace.NewSpan()
	appendMessagingProducerAttributes(span.Attributes())

	_, hasLegacyDestination := span.Attributes().Get("messaging.destination")
	_, hasLegacyKind := span.Attributes().Get("messaging.destination.kind")
	assert.False(t, hasLegacyDestination)
	assert.False(t, hasLegacyKind)
	value, hasV1 := span.Attributes().Get("messaging.destination.name")
	if assert.True(t, hasV1) {
		assert.Equal(t, "time.us.east.atlanta", value.AsString())
	}
}

func TestGenerateMessagingProducerSpanFeatureGates(t *testing.T) {
	testCases := []struct {
		name         string
		dontEmitV0   bool
		emitV1       bool
		expectedKeys []string
		absentKeys   []string
	}{
		{
			name:         "v0_only",
			dontEmitV0:   false,
			emitV1:       false,
			expectedKeys: []string{"messaging.destination"},
			absentKeys:   []string{"messaging.destination.name"},
		},
		{
			name:         "double_publish",
			dontEmitV0:   false,
			emitV1:       true,
			expectedKeys: []string{"messaging.destination", "messaging.destination.name"},
			absentKeys:   []string{},
		},
		{
			name:         "default_v1_only",
			dontEmitV0:   true,
			emitV1:       true,
			expectedKeys: []string{"messaging.destination.name"},
			absentKeys:   []string{"messaging.destination"},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			prevDontEmit := metadata.InternalCoreinternalGoldendatasetDontEmitV0MessagingConventionsFeatureGate.IsEnabled()
			prevEmitV1 := metadata.InternalCoreinternalGoldendatasetEmitV1MessagingConventionsFeatureGate.IsEnabled()
			require.NoError(t, featuregate.GlobalRegistry().Set(metadata.InternalCoreinternalGoldendatasetDontEmitV0MessagingConventionsFeatureGate.ID(), tc.dontEmitV0))
			require.NoError(t, featuregate.GlobalRegistry().Set(metadata.InternalCoreinternalGoldendatasetEmitV1MessagingConventionsFeatureGate.ID(), tc.emitV1))

			t.Cleanup(func() {
				require.NoError(t, featuregate.GlobalRegistry().Set(metadata.InternalCoreinternalGoldendatasetDontEmitV0MessagingConventionsFeatureGate.ID(), prevDontEmit))
				require.NoError(t, featuregate.GlobalRegistry().Set(metadata.InternalCoreinternalGoldendatasetEmitV1MessagingConventionsFeatureGate.ID(), prevEmitV1))
			})

			random := rand.Reader
			traceID := generateTraceID(random)
			spanInputs := &PICTSpanInputs{
				Parent:     SpanParentRoot,
				Tracestate: TraceStateEmpty,
				Kind:       SpanKindProducer,
				Attributes: SpanAttrMessagingProducer,
				Events:     SpanChildCountEmpty,
				Links:      SpanChildCountEmpty,
				Status:     SpanStatusOk,
			}
			span := ptrace.NewSpan()
			fillSpan(traceID, pcommon.SpanID([8]byte{}), "/gotest-parent", spanInputs, random, span)

			attrs := span.Attributes()
			for _, k := range tc.expectedKeys {
				_, ok := attrs.Get(k)
				assert.True(t, ok, "Expected attribute %s to be present", k)
			}
			for _, k := range tc.absentKeys {
				_, ok := attrs.Get(k)
				assert.False(t, ok, "Expected attribute %s to be absent", k)
			}
		})
	}
}

func TestNetworkV1Attributes(t *testing.T) {
	// net.host.port, net.peer.name, net.peer.port and net.transport (semconv v1.25.0)
	// are emitted as their v1.40.0 equivalents. On client spans the peer maps to
	// server.*; on server spans the host port maps to server.port and the peer port
	// to client.port.
	testCases := []struct {
		name           string
		appendAttrs    func(pcommon.Map)
		expectedValues map[string]any
	}{
		{
			name:        "database_sql_client",
			appendAttrs: appendDatabaseSQLAttributes,
			expectedValues: map[string]any{
				"server.address":    "shopdb.example.com",
				"server.port":       int64(3306),
				"network.transport": "tcp",
			},
		},
		{
			name:        "database_nosql_client",
			appendAttrs: appendDatabaseNoSQLAttributes,
			expectedValues: map[string]any{
				"server.address":    "mongodb0.example.com",
				"server.port":       int64(27017),
				"network.transport": "tcp",
			},
		},
		{
			name:        "http_server",
			appendAttrs: func(m pcommon.Map) { appendHTTPServerAttributes(true, m) },
			expectedValues: map[string]any{
				"server.port": int64(443),
			},
		},
		{
			name:        "grpc_client",
			appendAttrs: appendGRPCClientAttributes,
			expectedValues: map[string]any{
				"server.port": int64(8443),
			},
		},
		{
			name:        "max_count_server",
			appendAttrs: func(m pcommon.Map) { appendMaxCountAttributes(true, m) },
			expectedValues: map[string]any{
				"server.port": int64(443),
				"client.port": int64(39111),
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			attrs := pcommon.NewMap()
			tc.appendAttrs(attrs)

			for _, k := range []string{"net.host.port", "net.peer.name", "net.peer.port", "net.transport"} {
				_, ok := attrs.Get(k)
				assert.False(t, ok, "Expected attribute %s to be absent", k)
			}
			for k, want := range tc.expectedValues {
				v, ok := attrs.Get(k)
				if assert.True(t, ok, "Expected attribute %s to be present", k) {
					switch expected := want.(type) {
					case int64:
						assert.Equal(t, expected, v.Int(), "Unexpected value for attribute %s", k)
					case string:
						assert.Equal(t, expected, v.Str(), "Unexpected value for attribute %s", k)
					}
				}
			}
		})
	}
}
