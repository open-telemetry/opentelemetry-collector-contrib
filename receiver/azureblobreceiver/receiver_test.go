// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package azureblobreceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/azureblobreceiver"

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/collector/receiver/receivertest"

	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/azureblobreceiver/internal/metadata"
)

var (
	logsJSON   = []byte(`{"resourceLogs":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"dotnet"}}]},"scopeLogs":[{"scope":{},"logRecords":[{"timeUnixNano":"1643240673066096200","severityText":"Information","body":{"stringValue":"Message Body"},"flags":1,"traceId":"7b20d1349ef9b6d6f9d4d1d4a3ac2e82","spanId":"0c2ad924e1771630"}]}]}]}`)
	tracesJSON = []byte(`{"resourceSpans":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"FilterModule"}},{"key":"service.instance.id","value":{"stringValue":"7020adec-62a0-4cc6-9878-876fec16e961"}},{"key":"telemetry.sdk.name","value":{"stringValue":"opentelemetry"}},{"key":"telemetry.sdk.language","value":{"stringValue":"dotnet"}},{"key":"telemetry.sdk.version","value":{"stringValue":"1.2.0.268"}}]},"scopeSpans":[{"scope":{"name":"IoTSample.FilterModule"},"spans":[{"traceId":"b8c21a8a5aeb50b98f38d548cedc7068","spanId":"4951aca774f96da6","parentSpanId":"c4ad1e000ef8bb19","name":"Upstream","kind":"SPAN_KIND_CLIENT","startTimeUnixNano":"1645750319674336500","endTimeUnixNano":"1645750319678074800","status":{}},{"traceId":"b8c21a8a5aeb50b98f38d548cedc7068","spanId":"c4ad1e000ef8bb19","parentSpanId":"22ba720ac011163b","name":"FilterTemperature","kind":"SPAN_KIND_SERVER","startTimeUnixNano":"1645750319674157400","endTimeUnixNano":"1645750319678086500","attributes":[{"key":"MessageString","value":{"stringValue":"{\"machine\":{\"temperature\":100.2142046553614,\"pressure\":10.024403062003197},\"ambient\":{\"temperature\":20.759989948598662,\"humidity\":24},\"timeCreated\":\"2022-02-25T00:51:59.6685152Z\"}"}},{"key":"MachineTemperature","value":{"doubleValue":100.2142046553614}},{"key":"TemperatureThreshhold","value":{"intValue":"25"}}],"events":[{"timeUnixNano":"1645750319674315300","name":"Machine temperature 100.2142046553614 exceeds threshold 25"},{"timeUnixNano":"1645750319674324100","name":"Message passed threshold"}],"status":{}}]}]}]}`)
)

var testModes = []string{"eventhub", "polling"}

func TestNewReceiver(t *testing.T) {
	for _, mode := range testModes {
		t.Run(mode, func(tt *testing.T) {
			receiver, err := getBlobReceiver(tt, mode)

			require.NoError(tt, err)

			assert.NotNil(tt, receiver)
		})
	}
}

func TestConsumeLogsJSON(t *testing.T) {
	for _, mode := range testModes {
		t.Run(mode, func(tt *testing.T) {
			receiver, _ := getBlobReceiver(tt, mode)

			logsSink := new(consumertest.LogsSink)
			logsConsumer, ok := receiver.(logsDataConsumer)
			require.True(tt, ok)

			logsConsumer.setNextLogsConsumer(logsSink)

			err := logsConsumer.consumeLogs(tt.Context(), bytes.NewReader(logsJSON))
			require.NoError(tt, err)
			assert.Equal(tt, 1, logsSink.LogRecordCount())
		})
	}
}

func TestConsumeTracesJSON(t *testing.T) {
	for _, mode := range testModes {
		t.Run(mode, func(tt *testing.T) {
			receiver, _ := getBlobReceiver(tt, mode)

			tracesSink := new(consumertest.TracesSink)
			tracesConsumer, ok := receiver.(tracesDataConsumer)
			require.True(tt, ok)

			tracesConsumer.setNextTracesConsumer(tracesSink)

			err := tracesConsumer.consumeTraces(tt.Context(), bytes.NewReader(tracesJSON))
			require.NoError(tt, err)
			assert.Equal(tt, 2, tracesSink.SpanCount())
		})
	}
}

func TestConsumeLogsProto(t *testing.T) {
	jsonUnmarshaler := &plog.JSONUnmarshaler{}
	protoMarshaler := &plog.ProtoMarshaler{}

	logs, err := jsonUnmarshaler.UnmarshalLogs(logsJSON)
	require.NoError(t, err)
	logsProto, err := protoMarshaler.MarshalLogs(logs)
	require.NoError(t, err)

	for _, mode := range testModes {
		t.Run(mode, func(tt *testing.T) {
			receiver, _ := getBlobReceiverWithEncodings(tt, mode, EncodingOTLPProto, EncodingOTLPJSON)

			logsSink := new(consumertest.LogsSink)
			logsConsumer, ok := receiver.(logsDataConsumer)
			require.True(tt, ok)

			logsConsumer.setNextLogsConsumer(logsSink)

			err := logsConsumer.consumeLogs(tt.Context(), bytes.NewReader(logsProto))
			require.NoError(tt, err)
			assert.Equal(tt, 1, logsSink.LogRecordCount())
		})
	}
}

func TestConsumeTracesProto(t *testing.T) {
	jsonUnmarshaler := &ptrace.JSONUnmarshaler{}
	protoMarshaler := &ptrace.ProtoMarshaler{}

	traces, err := jsonUnmarshaler.UnmarshalTraces(tracesJSON)
	require.NoError(t, err)
	tracesProto, err := protoMarshaler.MarshalTraces(traces)
	require.NoError(t, err)

	for _, mode := range testModes {
		t.Run(mode, func(tt *testing.T) {
			receiver, _ := getBlobReceiverWithEncodings(tt, mode, EncodingOTLPJSON, EncodingOTLPProto)

			tracesSink := new(consumertest.TracesSink)
			tracesConsumer, ok := receiver.(tracesDataConsumer)
			require.True(tt, ok)

			tracesConsumer.setNextTracesConsumer(tracesSink)

			err := tracesConsumer.consumeTraces(tt.Context(), bytes.NewReader(tracesProto))
			require.NoError(tt, err)
			assert.Equal(tt, 2, tracesSink.SpanCount())
		})
	}
}

func TestConsumeLogsEncoding(t *testing.T) {
	jsonUnmarshaler := &plog.JSONUnmarshaler{}
	protoMarshaler := &plog.ProtoMarshaler{}

	logs, err := jsonUnmarshaler.UnmarshalLogs(logsJSON)
	require.NoError(t, err)
	logsProto, err := protoMarshaler.MarshalLogs(logs)
	require.NoError(t, err)

	tests := []struct {
		name      string
		encoding  string
		payload   []byte
		expectErr bool
	}{
		{name: "json encoding accepts json", encoding: EncodingOTLPJSON, payload: logsJSON, expectErr: false},
		{name: "json encoding rejects proto", encoding: EncodingOTLPJSON, payload: logsProto, expectErr: true},
		{name: "proto encoding accepts proto", encoding: EncodingOTLPProto, payload: logsProto, expectErr: false},
		{name: "proto encoding rejects json", encoding: EncodingOTLPProto, payload: logsJSON, expectErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			receiver, err := getBlobReceiverWithEncodings(t, "polling", tc.encoding, EncodingOTLPJSON)
			require.NoError(t, err)

			logsSink := new(consumertest.LogsSink)
			logsConsumer := receiver.(logsDataConsumer)
			logsConsumer.setNextLogsConsumer(logsSink)

			err = logsConsumer.consumeLogs(t.Context(), bytes.NewReader(tc.payload))
			if tc.expectErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
				assert.Equal(t, 1, logsSink.LogRecordCount())
			}
		})
	}
}

func TestUnknownEncodingExtension(t *testing.T) {
	tests := []struct {
		name           string
		logsEncoding   string
		tracesEncoding string
	}{
		{name: "missing logs encoding extension", logsEncoding: "missing_extension", tracesEncoding: EncodingOTLPJSON},
		{name: "missing traces encoding extension", logsEncoding: EncodingOTLPJSON, tracesEncoding: "missing_extension"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// The referenced extension is not registered with the host, so
			// resolution fails.
			_, err := getBlobReceiverWithEncodings(t, "polling", tc.logsEncoding, tc.tracesEncoding)
			require.ErrorContains(t, err, "not found")
		})
	}
}

func TestWrongExtensionType(t *testing.T) {
	host := &hostWithExtensions{
		extensions: map[component.ID]component.Component{
			component.MustNewID("not_an_unmarshaler"): &nonUnmarshalerExtension{},
		},
	}

	_, err := getBlobReceiverWithHost(t, "polling", "not_an_unmarshaler", EncodingOTLPJSON, host)
	require.ErrorContains(t, err, "is not a logs decoder or unmarshaler")
}

func TestConsumeWithEncodingExtension(t *testing.T) {
	encID := component.MustNewID("fake_encoding")
	host := &hostWithExtensions{
		extensions: map[component.ID]component.Component{
			encID: &fakeUnmarshalerExtension{},
		},
	}

	receiver, err := getBlobReceiverWithHost(t, "polling", encID.String(), encID.String(), host)
	require.NoError(t, err)

	logsSink := new(consumertest.LogsSink)
	logsConsumer := receiver.(logsDataConsumer)
	logsConsumer.setNextLogsConsumer(logsSink)
	require.NoError(t, logsConsumer.consumeLogs(t.Context(), bytes.NewReader([]byte("anything"))))
	assert.Equal(t, 1, logsSink.LogRecordCount())

	tracesSink := new(consumertest.TracesSink)
	tracesConsumer := receiver.(tracesDataConsumer)
	tracesConsumer.setNextTracesConsumer(tracesSink)
	require.NoError(t, tracesConsumer.consumeTraces(t.Context(), bytes.NewReader([]byte("anything"))))
	assert.Equal(t, 1, tracesSink.SpanCount())
}

// TestStartShutdown exercises the full lifecycle, including unmarshaler
// resolution and the blob poller started by Start.
func TestStartShutdown(t *testing.T) {
	receiver, err := getBlobReceiver(t, "polling")
	require.NoError(t, err)

	require.NoError(t, receiver.Start(t.Context(), componenttest.NewNopHost()))
	require.NoError(t, receiver.Shutdown(t.Context()))
}

// hostWithExtensions is a component.Host that exposes a fixed set of extensions.
type hostWithExtensions struct {
	component.Host
	extensions map[component.ID]component.Component
}

func (h *hostWithExtensions) GetExtensions() map[component.ID]component.Component {
	return h.extensions
}

// nonUnmarshalerExtension is an extension that does not implement any
// unmarshaler interface.
type nonUnmarshalerExtension struct{}

func (nonUnmarshalerExtension) Start(context.Context, component.Host) error { return nil }
func (nonUnmarshalerExtension) Shutdown(context.Context) error              { return nil }

// fakeUnmarshalerExtension is an encoding extension that unmarshals any input
// into a single log record and a single span.
type fakeUnmarshalerExtension struct{}

func (fakeUnmarshalerExtension) Start(context.Context, component.Host) error { return nil }
func (fakeUnmarshalerExtension) Shutdown(context.Context) error              { return nil }

func (fakeUnmarshalerExtension) UnmarshalLogs([]byte) (plog.Logs, error) {
	logs := plog.NewLogs()
	logs.ResourceLogs().AppendEmpty().ScopeLogs().AppendEmpty().LogRecords().AppendEmpty()
	return logs, nil
}

func (fakeUnmarshalerExtension) UnmarshalTraces([]byte) (ptrace.Traces, error) {
	traces := ptrace.NewTraces()
	traces.ResourceSpans().AppendEmpty().ScopeSpans().AppendEmpty().Spans().AppendEmpty()
	return traces, nil
}

func TestConsumeCompressedLogsJSON(t *testing.T) {
	tests := []struct {
		name        string
		compression string
		data        []byte
		expectErr   bool
	}{
		{name: "gzip", compression: CompressionGzip, data: gzipBytes(t, logsJSON)},
		{name: "gzip with uncompressed payload", compression: CompressionGzip, data: logsJSON, expectErr: true},
		{name: "auto with compressed payload", compression: CompressionAuto, data: gzipBytes(t, logsJSON)},
		{name: "auto with uncompressed payload", compression: CompressionAuto, data: logsJSON},
		{name: "auto with truncated payload", compression: CompressionAuto, data: gzipBytes(t, logsJSON)[:20], expectErr: true},
		{name: "none", compression: CompressionNone, data: logsJSON},
		{name: "none with compressed payload", compression: CompressionNone, data: gzipBytes(t, logsJSON), expectErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(tt *testing.T) {
			receiver, err := getBlobReceiverWithCompression(tt, tc.compression)
			require.NoError(tt, err)

			logsSink := new(consumertest.LogsSink)
			receiver.(logsDataConsumer).setNextLogsConsumer(logsSink)

			err = receiver.(logsDataConsumer).consumeLogs(tt.Context(), bytes.NewReader(tc.data))
			if tc.expectErr {
				require.Error(tt, err)
				require.Empty(tt, logsSink.AllLogs())

				payload := logsJSON
				if tc.compression != CompressionNone {
					payload = gzipBytes(tt, payload)
				}
				err = receiver.(logsDataConsumer).consumeLogs(tt.Context(), bytes.NewReader(payload))
			}

			require.NoError(tt, err)
			require.Len(tt, logsSink.AllLogs(), 1)
			assert.Equal(tt, "Message Body", logsSink.AllLogs()[0].ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Body().Str())
		})
	}
}

func TestConsumeCompressedTracesJSON(t *testing.T) {
	receiver, err := getBlobReceiverWithCompression(t, CompressionAuto)
	require.NoError(t, err)

	tracesSink := new(consumertest.TracesSink)
	receiver.(tracesDataConsumer).setNextTracesConsumer(tracesSink)

	payload := gzipBytes(t, tracesJSON)
	require.Error(t, receiver.(tracesDataConsumer).consumeTraces(t.Context(), bytes.NewReader(payload[:len(payload)-1])))
	require.Empty(t, tracesSink.AllTraces())

	require.NoError(t, receiver.(tracesDataConsumer).consumeTraces(t.Context(), bytes.NewReader(payload)))
	require.Len(t, tracesSink.AllTraces(), 1)
	assert.Equal(t, 2, tracesSink.AllTraces()[0].SpanCount())
}

func gzipBytes(t *testing.T, data []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	writer := gzip.NewWriter(&buf)
	_, err := writer.Write(data)
	require.NoError(t, err)
	require.NoError(t, writer.Close())
	return buf.Bytes()
}

func getBlobReceiver(t *testing.T, mode string) (component.Component, error) {
	return getBlobReceiverWithEncodings(t, mode, EncodingOTLPJSON, EncodingOTLPJSON)
}

func getBlobReceiverWithEncodings(t *testing.T, mode, logsEncoding, tracesEncoding string) (component.Component, error) {
	return getBlobReceiverWithHost(t, mode, logsEncoding, tracesEncoding, componenttest.NewNopHost())
}

func getBlobReceiverWithCompression(t *testing.T, compression string) (component.Component, error) {
	set := receivertest.NewNopSettings(metadata.Type)
	r, err := newReceiver(set, getBlobEventHandler(t, newMockBlobClient()), EncodingOTLPJSON, EncodingOTLPJSON, compression)
	if err != nil {
		return nil, err
	}
	if err := r.(*blobReceiver).resolveEncodings(componenttest.NewNopHost()); err != nil {
		return r, err
	}
	return r, nil
}

// getBlobReceiverWithHost builds a receiver and resolves its unmarshalers
// against host, the same way Start does, but without starting the blob poller.
func getBlobReceiverWithHost(t *testing.T, mode, logsEncoding, tracesEncoding string, host component.Host) (component.Component, error) {
	set := receivertest.NewNopSettings(metadata.Type)
	var blobEventHandler eventHandler
	switch mode {
	case "eventhub":
		blobEventHandler = getEventHubEventHandler(t, newMockBlobClient())
	case "polling":
		blobEventHandler = getBlobEventHandler(t, newMockBlobClient())
	default:
		return nil, errors.New("invalid mode")
	}

	r, err := newReceiver(set, blobEventHandler, logsEncoding, tracesEncoding, CompressionNone)
	if err != nil {
		return nil, err
	}
	if err := r.(*blobReceiver).resolveEncodings(host); err != nil {
		return r, err
	}
	return r, nil
}
