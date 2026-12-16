// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package awsxrayexporter

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/service/xray"
	smithyhttp "github.com/aws/smithy-go/transport/http"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/exporter"
	"go.opentelemetry.io/collector/exporter/exportertest"
	"go.opentelemetry.io/collector/featuregate"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/awsxrayexporter/internal/metadata"
	awsxray "github.com/open-telemetry/opentelemetry-collector-contrib/internal/aws/xray"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/aws/xray/telemetry"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/aws/xray/telemetry/telemetrytest"
)

type mockXRayClient struct {
	putTraceSegmentsCalls int
	lastPutTraceSegments  *xray.PutTraceSegmentsInput
}

var _ awsxray.XRayClient = (*mockXRayClient)(nil)

func (m *mockXRayClient) PutTraceSegments(_ context.Context, params *xray.PutTraceSegmentsInput, _ ...func(*xray.Options)) (*xray.PutTraceSegmentsOutput, error) {
	m.putTraceSegmentsCalls++
	m.lastPutTraceSegments = params

	return nil, &awshttp.ResponseError{
		ResponseError: &smithyhttp.ResponseError{
			Response: &smithyhttp.Response{
				Response: &http.Response{StatusCode: http.StatusBadRequest},
			},
		},
	}
}

func (*mockXRayClient) PutTelemetryRecords(context.Context, *xray.PutTelemetryRecordsInput, ...func(*xray.Options)) (*xray.PutTelemetryRecordsOutput, error) {
	return nil, nil
}

func TestTraceExport(t *testing.T) {
	traceExporter := initializeTracesExporter(t, generateConfig(t), telemetrytest.NewNopRegistry())
	ctx := t.Context()
	td := constructSpanData()
	err := traceExporter.ConsumeTraces(ctx, td)
	assert.Error(t, err)
	err = traceExporter.Shutdown(ctx)
	assert.NoError(t, err)
}

func TestNewTracesExporterWithClientRPCGateValidation(t *testing.T) {
	for testCaseName, tt := range map[string]struct {
		EmitV1RPCConventions     bool
		DontEmitV0RPCConventions bool
		shouldReturnError        bool
	}{
		"both gates disabled allows startup": {
			EmitV1RPCConventions:     false,
			DontEmitV0RPCConventions: false,
			shouldReturnError:        false,
		},
		"v1 RPC with v0 fallback allows startup": {
			EmitV1RPCConventions:     true,
			DontEmitV0RPCConventions: false,
			shouldReturnError:        false,
		},
		"v1 RPC with v0 disabled allows startup": {
			EmitV1RPCConventions:     true,
			DontEmitV0RPCConventions: true,
			shouldReturnError:        false,
		},
		"v0 disabled without v1 RPC rejects startup": {
			EmitV1RPCConventions:     false,
			DontEmitV0RPCConventions: true,
			shouldReturnError:        true,
		},
	} {
		t.Run(testCaseName, func(t *testing.T) {
			setFeatureGate(t, metadata.ExporterAwsxrayEmitV1RPCConventionsFeatureGate, tt.EmitV1RPCConventions)
			setFeatureGate(t, metadata.ExporterAwsxrayDontEmitV0RPCConventionsFeatureGate, tt.DontEmitV0RPCConventions)
			t.Cleanup(func() {
				unsetFeatureGate(t, metadata.ExporterAwsxrayEmitV1RPCConventionsFeatureGate)
				unsetFeatureGate(t, metadata.ExporterAwsxrayDontEmitV0RPCConventionsFeatureGate)
			})

			ctx := t.Context()
			exp, err := newTracesExporterWithClient(ctx, generateConfig(t), exportertest.NewNopSettings(metadata.Type),
				telemetrytest.NewNopRegistry(), aws.Config{}, &mockXRayClient{})
			require.NoError(t, err)
			err = exp.Start(ctx, componenttest.NewNopHost())
			if tt.shouldReturnError {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			require.NoError(t, exp.Shutdown(ctx))
		})
	}
}

func TestXraySpanTraceResourceExtraction(t *testing.T) {
	td := constructSpanData()
	logger, _ := zap.NewProduction()
	assert.Len(t, extractResourceSpans(generateConfig(t), logger, td), 2, "2 spans have xay trace id")
}

func TestXrayAndW3CSpanTraceExport(t *testing.T) {
	traceExporter := initializeTracesExporter(t, generateConfig(t), telemetrytest.NewNopRegistry())
	ctx := t.Context()
	td := constructXrayAndW3CSpanData()
	err := traceExporter.ConsumeTraces(ctx, td)
	assert.Error(t, err)
	err = traceExporter.Shutdown(ctx)
	assert.NoError(t, err)
}

func TestXrayAndW3CSpanTraceResourceExtraction(t *testing.T) {
	setSkipTimestampValidation(t, true)
	td := constructXrayAndW3CSpanData()
	logger, _ := zap.NewProduction()
	assert.Len(t, extractResourceSpans(generateConfig(t), logger, td), 4, "4 spans have xray/w3c trace id")
}

func TestW3CSpanTraceResourceExtraction(t *testing.T) {
	setSkipTimestampValidation(t, true)
	td := constructW3CSpanData()
	logger, _ := zap.NewProduction()
	assert.Len(t, extractResourceSpans(generateConfig(t), logger, td), 2, "2 spans have w3c trace id")
}

func TestTelemetryEnabled(t *testing.T) {
	// replace global registry for test
	registry := telemetry.NewRegistry()
	sink := telemetrytest.NewSenderSink()
	// preload the sender that the exporter will use
	set := exportertest.NewNopSettings(metadata.Type)
	sender, loaded := registry.LoadOrStore(set.ID, sink)
	require.False(t, loaded)
	require.NotNil(t, sender)
	require.Equal(t, sink, sender)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer ts.Close()

	cfg := generateConfig(t)
	cfg.TelemetryConfig.Enabled = true
	client := &mockXRayClient{}
	traceExporter, err := newTracesExporterWithClient(t.Context(), cfg, set, registry, aws.Config{}, client)
	assert.NoError(t, err)
	ctx := t.Context()
	assert.NoError(t, traceExporter.Start(ctx, componenttest.NewNopHost()))
	td := constructSpanData()
	err = traceExporter.ConsumeTraces(ctx, td)
	assert.Error(t, err)
	err = traceExporter.Shutdown(ctx)
	assert.NoError(t, err)
	assert.EqualValues(t, 1, sink.StartCount.Load())
	assert.EqualValues(t, 1, sink.StopCount.Load())
	assert.Equal(t, 1, client.putTraceSegmentsCalls)
	require.NotNil(t, client.lastPutTraceSegments)
	require.NotEmpty(t, client.lastPutTraceSegments.TraceSegmentDocuments)
	assert.True(t, sink.HasRecording())
	got := sink.Rotate()
	assert.True(t, *got.BackendConnectionErrors.HTTPCode4XXCount == 1 || *got.BackendConnectionErrors.OtherCount == 1)
}

// deadlineXRayClient records the deadline of the context passed to PutTraceSegments.
type deadlineXRayClient struct {
	mockXRayClient
	deadline    time.Time
	hasDeadline bool
}

func (m *deadlineXRayClient) PutTraceSegments(ctx context.Context, _ *xray.PutTraceSegmentsInput, _ ...func(*xray.Options)) (*xray.PutTraceSegmentsOutput, error) {
	m.deadline, m.hasDeadline = ctx.Deadline()
	return &xray.PutTraceSegmentsOutput{}, nil
}

func TestTimeoutAppliesToPutTraceSegments(t *testing.T) {
	cfg := generateConfig(t)
	cfg.TimeoutSettings.Timeout = 30 * time.Second
	client := &deadlineXRayClient{}
	traceExporter, err := newTracesExporterWithClient(t.Context(), cfg, exportertest.NewNopSettings(metadata.Type), telemetrytest.NewNopRegistry(), aws.Config{}, client)
	require.NoError(t, err)
	require.NoError(t, traceExporter.Start(t.Context(), componenttest.NewNopHost()))

	start := time.Now()
	require.NoError(t, traceExporter.ConsumeTraces(t.Context(), constructSpanData()))
	require.NoError(t, traceExporter.Shutdown(t.Context()))

	require.True(t, client.hasDeadline)
	assert.WithinDuration(t, start.Add(cfg.TimeoutSettings.Timeout), client.deadline, 5*time.Second)
}

func BenchmarkForTracesExporter(b *testing.B) {
	traceExporter := initializeTracesExporter(b, generateConfig(b), telemetrytest.NewNopRegistry())
	for b.Loop() {
		b.StopTimer()
		ctx := b.Context()
		td := constructSpanData()
		b.StartTimer()
		err := traceExporter.ConsumeTraces(ctx, td)
		assert.Error(b, err)
	}
}

func setFeatureGate(t *testing.T, gate *featuregate.Gate, enabled bool) {
	t.Helper()
	require.NoError(t, featuregate.GlobalRegistry().Set(gate.ID(), enabled))
}

func unsetFeatureGate(t *testing.T, gate *featuregate.Gate) {
	t.Helper()
	setFeatureGate(t, gate, false)
}

func initializeTracesExporter(tb testing.TB, exporterConfig *Config, registry telemetry.Registry) exporter.Traces {
	tb.Helper()
	traceExporter, err := newTracesExporter(tb.Context(), exporterConfig, exportertest.NewNopSettings(metadata.Type), registry)
	if err != nil {
		panic(err)
	}
	return traceExporter
}

func generateConfig(tb testing.TB) *Config {
	tb.Setenv("AWS_ACCESS_KEY_ID", "AKIASSWVJUY4PZXXXXXX")
	tb.Setenv("AWS_SECRET_ACCESS_KEY", "XYrudg2H87u+ADAAq19Wqx3D41a09RsTXXXXXXXX")
	tb.Setenv("AWS_DEFAULT_REGION", "us-east-1")
	tb.Setenv("AWS_REGION", "us-east-1")
	factory := NewFactory()
	exporterConfig := factory.CreateDefaultConfig().(*Config)
	exporterConfig.AWSSessionSettings.Region = "us-east-1"
	exporterConfig.AWSSessionSettings.LocalMode = true
	return exporterConfig
}

func constructSpanData() ptrace.Traces {
	resource := constructResource()

	traces := ptrace.NewTraces()
	rspans := traces.ResourceSpans().AppendEmpty()
	resource.CopyTo(rspans.Resource())
	ispans := rspans.ScopeSpans().AppendEmpty()
	constructXrayTraceSpanData(ispans)
	return traces
}

func constructW3CSpanData() ptrace.Traces {
	resource := constructResource()
	traces := ptrace.NewTraces()
	rspans := traces.ResourceSpans().AppendEmpty()
	resource.CopyTo(rspans.Resource())
	ispans := rspans.ScopeSpans().AppendEmpty()
	constructW3CFormatTraceSpanData(ispans)
	return traces
}

func constructXrayAndW3CSpanData() ptrace.Traces {
	resource := constructResource()
	traces := ptrace.NewTraces()
	rspans := traces.ResourceSpans().AppendEmpty()
	resource.CopyTo(rspans.Resource())
	ispans := rspans.ScopeSpans().AppendEmpty()
	constructXrayTraceSpanData(ispans)
	constructW3CFormatTraceSpanData(ispans)
	return traces
}

func constructXrayTraceSpanData(ispans ptrace.ScopeSpans) {
	constructHTTPClientSpan(newTraceID()).CopyTo(ispans.Spans().AppendEmpty())
	constructHTTPServerSpan(newTraceID()).CopyTo(ispans.Spans().AppendEmpty())
}

func constructW3CFormatTraceSpanData(ispans ptrace.ScopeSpans) {
	constructHTTPClientSpan(constructW3CTraceID()).CopyTo(ispans.Spans().AppendEmpty())
	constructHTTPServerSpan(constructW3CTraceID()).CopyTo(ispans.Spans().AppendEmpty())
}

func constructResource() pcommon.Resource {
	resource := pcommon.NewResource()
	attrs := resource.Attributes()
	attrs.PutStr("service.name", "signup_aggregator")
	attrs.PutStr("container.name", "signup_aggregator")
	attrs.PutStr("container.image.name", "otel/signupaggregator")
	attrs.PutStr("container.image.tag", "v1")
	attrs.PutStr("cloud.provider", "aws")
	attrs.PutStr("cloud.account.id", "999999998")
	attrs.PutStr("cloud.region", "us-west-2")
	attrs.PutStr("cloud.availability_zone", "us-west-1b")
	return resource
}

func constructHTTPClientSpan(traceID pcommon.TraceID) ptrace.Span {
	attributes := make(map[string]any)
	attributes["http.method"] = http.MethodGet
	attributes["http.url"] = "https://api.example.com/users/junit"
	attributes["http.response.status_code"] = 200
	endTime := time.Now().Round(time.Second)
	startTime := endTime.Add(-90 * time.Second)
	spanAttributes := constructSpanAttributes(attributes)

	span := ptrace.NewSpan()
	span.SetTraceID(traceID)
	span.SetSpanID(newSegmentID())
	span.SetParentSpanID(newSegmentID())
	span.SetName("/users/junit")
	span.SetKind(ptrace.SpanKindClient)
	span.SetStartTimestamp(pcommon.NewTimestampFromTime(startTime))
	span.SetEndTimestamp(pcommon.NewTimestampFromTime(endTime))

	status := ptrace.NewStatus()
	status.SetCode(0)
	status.SetMessage("OK")
	status.CopyTo(span.Status())

	spanAttributes.CopyTo(span.Attributes())
	return span
}

func constructHTTPServerSpan(traceID pcommon.TraceID) ptrace.Span {
	attributes := make(map[string]any)
	attributes["http.method"] = http.MethodGet
	attributes["http.url"] = "https://api.example.com/users/junit"
	attributes["http.client_ip"] = "192.168.15.32"
	attributes["http.response.status_code"] = 200
	endTime := time.Now().Round(time.Second)
	startTime := endTime.Add(-90 * time.Second)
	spanAttributes := constructSpanAttributes(attributes)

	span := ptrace.NewSpan()
	span.SetTraceID(traceID)
	span.SetSpanID(newSegmentID())
	span.SetParentSpanID(newSegmentID())
	span.SetName("/users/junit")
	span.SetKind(ptrace.SpanKindServer)
	span.SetStartTimestamp(pcommon.NewTimestampFromTime(startTime))
	span.SetEndTimestamp(pcommon.NewTimestampFromTime(endTime))

	status := ptrace.NewStatus()
	status.SetCode(0)
	status.SetMessage("OK")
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
		default:
			attrs.PutStr(key, fmt.Sprintf("%v", value))
		}
	}
	return attrs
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

func constructW3CTraceID() pcommon.TraceID {
	var r [16]byte
	_, err := rand.Read(r[:])
	if err != nil {
		panic(err)
	}
	return r
}

func newSegmentID() pcommon.SpanID {
	var r [8]byte
	_, err := rand.Read(r[:])
	if err != nil {
		panic(err)
	}
	return r
}
