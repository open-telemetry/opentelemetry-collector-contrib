// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package jaegerreceiver

import (
	"bytes"
	"encoding/binary"
	"net"
	"testing"
	"time"

	"github.com/apache/thrift/lib/go/thrift"
	"github.com/jaegertracing/jaeger-idl/model/v1"
	"github.com/jaegertracing/jaeger-idl/thrift-gen/agent"
	jaegerthrift "github.com/jaegertracing/jaeger-idl/thrift-gen/jaeger"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/config/configoptional"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/collector/receiver/receivertest"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/common/testutil"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/translator/jaeger"
	jaegerconvert "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/translator/jaeger/jaegerthriftcoverter"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/jaegerreceiver/internal/metadata"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/jaegerreceiver/internal/udpserver/thriftudp"
)

var jaegerAgent = component.NewIDWithName(metadata.Type, "agent_test")

func TestJaegerAgentUDP_ThriftCompact(t *testing.T) {
	addr := testutil.GetAvailableLocalNetworkAddress(t, "udp")
	testJaegerAgent(t, addr, Protocols{
		ThriftCompactUDP: configoptional.Some(ProtocolUDP{
			Endpoint:        addr,
			ServerConfigUDP: defaultServerConfigUDP(),
		}),
	})
}

func TestJaegerAgentUDP_ThriftCompact_InvalidPort(t *testing.T) {
	config := Protocols{
		ThriftCompactUDP: configoptional.Some(ProtocolUDP{
			Endpoint:        "0.0.0.0:999999",
			ServerConfigUDP: defaultServerConfigUDP(),
		}),
	}
	set := receivertest.NewNopSettings(metadata.Type)
	jr, err := newJaegerReceiver(jaegerAgent, config, nil, set)
	require.NoError(t, err)

	assert.Error(t, jr.Start(t.Context(), componenttest.NewNopHost()), "should not have been able to startTraceReception")

	require.NoError(t, jr.Shutdown(t.Context()))
}

func TestJaegerAgentUDP_ThriftBinary(t *testing.T) {
	addr := testutil.GetAvailableLocalNetworkAddress(t, "udp")
	testJaegerAgent(t, addr, Protocols{
		ThriftBinaryUDP: configoptional.Some(ProtocolUDP{
			Endpoint:        addr,
			ServerConfigUDP: defaultServerConfigUDP(),
		}),
	})
}

func TestJaegerAgentUDP_ThriftBinary_PortInUse(t *testing.T) {
	// This test confirms that the thrift binary port is opened correctly.  This is all we can test at the moment.  See above.
	addr := testutil.GetAvailableLocalNetworkAddress(t, "udp")

	config := Protocols{
		ThriftBinaryUDP: configoptional.Some(ProtocolUDP{
			Endpoint:        addr,
			ServerConfigUDP: defaultServerConfigUDP(),
		}),
	}
	set := receivertest.NewNopSettings(metadata.Type)
	jr, err := newJaegerReceiver(jaegerAgent, config, nil, set)
	require.NoError(t, err)

	assert.NoError(t, jr.startAgent(), "Start failed")
	t.Cleanup(func() { require.NoError(t, jr.Shutdown(t.Context())) })

	l, err := net.ListenPacket("udp", addr)
	assert.Error(t, err, "should not have been able to listen to the port")

	if l != nil {
		l.Close()
	}
}

func TestJaegerAgentUDP_ThriftBinary_InvalidPort(t *testing.T) {
	config := Protocols{
		ThriftBinaryUDP: configoptional.Some(ProtocolUDP{
			Endpoint:        "0.0.0.0:999999",
			ServerConfigUDP: defaultServerConfigUDP(),
		}),
	}
	set := receivertest.NewNopSettings(metadata.Type)
	jr, err := newJaegerReceiver(jaegerAgent, config, nil, set)
	require.NoError(t, err)

	assert.Error(t, jr.Start(t.Context(), componenttest.NewNopHost()), "should not have been able to startTraceReception")

	require.NoError(t, jr.Shutdown(t.Context()))
}

func testJaegerAgent(t *testing.T, agentEndpoint string, receiverConfig Protocols) {
	// 1. Create the Jaeger receiver aka "server"
	sink := new(consumertest.TracesSink)
	set := receivertest.NewNopSettings(metadata.Type)
	jr, err := newJaegerReceiver(jaegerAgent, receiverConfig, sink, set)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, jr.Shutdown(t.Context())) })

	for range 3 {
		err = jr.Start(t.Context(), componenttest.NewNopHost())
		if err == nil {
			break
		}

		time.Sleep(50 * time.Millisecond)
	}
	require.NoError(t, err, "Start failed")

	// 2. Then send spans to the Jaeger receiver.
	jexp, err := newClientUDP(agentEndpoint, jr.config.ThriftBinaryUDP.HasValue())
	require.NoError(t, err, "Failed to create the Jaeger OpenTelemetry exporter for the live application")

	// 3. An unsupported legacy Zipkin batch must not stop the receiver.
	require.NoError(t, jexp.EmitZipkinBatch(t.Context(), nil))

	// 4. Now finally send some spans
	td := generateTraceData()
	batches := jaeger.ProtoFromTraces(td)
	for _, batch := range batches {
		require.NoError(t, jexp.EmitBatch(t.Context(), modelToThrift(batch)))
	}

	require.Eventually(t, func() bool {
		return sink.SpanCount() > 0
	}, 10*time.Second, 5*time.Millisecond)

	gotTraces := sink.AllTraces()
	require.Len(t, gotTraces, 1)
	assert.Equal(t, td, gotTraces[0])
}

func newClientUDP(hostPort string, binary bool) (*agent.AgentClient, error) {
	clientTransport, err := thriftudp.NewTUDPClientTransport(hostPort, "")
	if err != nil {
		return nil, err
	}
	var protocolFactory thrift.TProtocolFactory
	if binary {
		protocolFactory = thrift.NewTBinaryProtocolFactoryConf(nil)
	} else {
		protocolFactory = thrift.NewTCompactProtocolFactoryConf(nil)
	}
	return agent.NewAgentClientFactory(clientTransport, protocolFactory), nil
}

// Cannot use the testdata because timestamps are nanoseconds.
func generateTraceData() ptrace.Traces {
	td := ptrace.NewTraces()
	rs := td.ResourceSpans().AppendEmpty()
	rs.Resource().Attributes().PutStr("service.name", "test")
	span := rs.ScopeSpans().AppendEmpty().Spans().AppendEmpty()
	span.SetSpanID([8]byte{0, 1, 2, 3, 4, 5, 6, 7})
	span.SetTraceID([16]byte{0, 1, 2, 3, 4, 5, 6, 7, 7, 6, 5, 4, 3, 2, 1, 0})
	span.SetStartTimestamp(1581452772000000000)
	span.SetEndTimestamp(1581452773000000000)
	return td
}

func modelToThrift(batch *model.Batch) *jaegerthrift.Batch {
	return &jaegerthrift.Batch{
		Process: processModelToThrift(batch.Process),
		Spans:   jaegerconvert.FromDomain(batch.Spans),
	}
}

func processModelToThrift(process *model.Process) *jaegerthrift.Process {
	if process == nil {
		return nil
	}
	return &jaegerthrift.Process{
		ServiceName: process.ServiceName,
	}
}

func TestJaegerAgentUDP_MaxMessageSizeBounded(t *testing.T) {
	buildBinaryOversizedStringPayload := func(declaredStringLen uint32) []byte {
		var buf bytes.Buffer
		// Message begin: VERSION_1 | CALL, "emitBatch", seqId 0
		buf.Write(binary.BigEndian.AppendUint32(nil, uint32(thrift.VERSION_1)|uint32(thrift.CALL)))
		buf.Write(binary.BigEndian.AppendUint32(nil, uint32(len("emitBatch"))))
		buf.WriteString("emitBatch")
		buf.Write(binary.BigEndian.AppendUint32(nil, 0))
		// Arg 1: STRUCT Batch
		buf.Write([]byte{byte(thrift.STRUCT), 0x00, 0x01})
		// Field 1: STRUCT Process
		buf.Write([]byte{byte(thrift.STRUCT), 0x00, 0x01})
		// Field 1: STRING serviceName declaring declaredStringLen bytes with no body
		buf.Write([]byte{byte(thrift.STRING), 0x00, 0x01})
		buf.Write(binary.BigEndian.AppendUint32(nil, declaredStringLen))
		return buf.Bytes()
	}

	buildCompactOversizedStringPayload := func(declaredStringLen uint64) []byte {
		var buf bytes.Buffer
		// Message begin: protocol ID 0x82, (CALL<<5)|version(1), seqId 0, "emitBatch"
		buf.Write([]byte{0x82, 0x21, 0x00, byte(len("emitBatch"))})
		buf.WriteString("emitBatch")
		// Arg 1: delta 1, STRUCT (12)
		buf.WriteByte((1 << 4) | 12)
		// Field 1: delta 1, STRUCT (12)
		buf.WriteByte((1 << 4) | 12)
		// Field 1: delta 1, BINARY/STRING (8), varint(declaredStringLen) with no body
		buf.WriteByte((1 << 4) | 8)
		var lenBuf [binary.MaxVarintLen32]byte
		n := binary.PutUvarint(lenBuf[:], declaredStringLen)
		buf.Write(lenBuf[:n])
		return buf.Bytes()
	}

	tests := []struct {
		name          string
		binary        bool
		maxPacketSize int
		wantErr       string
		payload       []byte
	}{
		{
			name:          "binary_default_max_packet_size",
			binary:        true,
			maxPacketSize: defaultMaxPacketSize,
			wantErr:       "size exceeded max allowed: 100000",
			payload:       buildBinaryOversizedStringPayload(100_000),
		},
		{
			name:          "compact_default_max_packet_size",
			binary:        false,
			maxPacketSize: defaultMaxPacketSize,
			wantErr:       "size exceeded max allowed: 100000",
			payload:       buildCompactOversizedStringPayload(100_000),
		},
		{
			name:          "binary_custom_max_packet_size",
			binary:        true,
			maxPacketSize: 1024,
			wantErr:       "size exceeded max allowed: 2048",
			payload:       buildBinaryOversizedStringPayload(2048),
		},
		{
			name:          "compact_custom_max_packet_size",
			binary:        false,
			maxPacketSize: 1024,
			wantErr:       "size exceeded max allowed: 2048",
			payload:       buildCompactOversizedStringPayload(2048),
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			addr := testutil.GetAvailableLocalNetworkAddress(t, "udp")
			serverCfg := defaultServerConfigUDP()
			serverCfg.MaxPacketSize = tc.maxPacketSize
			udpCfg := configoptional.Some(ProtocolUDP{
				Endpoint:        addr,
				ServerConfigUDP: serverCfg,
			})
			var cfg Protocols
			if tc.binary {
				cfg.ThriftBinaryUDP = udpCfg
			} else {
				cfg.ThriftCompactUDP = udpCfg
			}

			core, logs := observer.New(zap.ErrorLevel)
			set := receivertest.NewNopSettings(metadata.Type)
			set.Logger = zap.New(core)
			sink := new(consumertest.TracesSink)
			jr, err := newJaegerReceiver(jaegerAgent, cfg, sink, set)
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, jr.Shutdown(t.Context())) })

			require.NoError(t, jr.Start(t.Context(), componenttest.NewNopHost()))

			conn, err := net.Dial("udp", addr)
			require.NoError(t, err)
			defer conn.Close()

			_, err = conn.Write(tc.payload)
			require.NoError(t, err)

			require.Eventually(t, func() bool {
				return logs.Len() > 0
			}, 5*time.Second, 5*time.Millisecond)
			assert.Contains(t, logs.All()[0].ContextMap()["error"], tc.wantErr)

			// Verify the receiver still processes valid batches afterward.
			jexp, err := newClientUDP(addr, tc.binary)
			require.NoError(t, err)
			td := generateTraceData()
			for _, batch := range jaeger.ProtoFromTraces(td) {
				require.NoError(t, jexp.EmitBatch(t.Context(), modelToThrift(batch)))
			}
			require.Eventually(t, func() bool {
				return sink.SpanCount() > 0
			}, 5*time.Second, 5*time.Millisecond)
			assert.Equal(t, td, sink.AllTraces()[0])
		})
	}
}
