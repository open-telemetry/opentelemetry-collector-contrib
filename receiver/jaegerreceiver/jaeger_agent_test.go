// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package jaegerreceiver

import (
	"bytes"
	"encoding/binary"
	"net"
	"runtime"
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
	"go.uber.org/zap/zapcore"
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

func TestJaegerAgentUDP_MaxMessageSize(t *testing.T) {
	// EmitBatch RPC payloads declaring a 100,000,000-byte Process.serviceName
	// string while carrying no string data. With MaxMessageSize bounded to
	// MaxPacketSize (65,000 by default), both Binary and Compact UDP decoders
	// must reject the oversized field with SIZE_LIMIT rather than using the
	// 100 MB Apache Thrift default.
	const oversizedStrLen = 100_000_000

	buildBinaryPayload := func() []byte {
		var p bytes.Buffer
		// TBinaryProtocol message header: strict version (0x80010000) | ONEWAY (4)
		p.Write(binary.BigEndian.AppendUint32(nil, 0x80010004))
		p.Write(binary.BigEndian.AppendUint32(nil, uint32(len("emitBatch"))))
		p.WriteString("emitBatch")
		p.Write(binary.BigEndian.AppendUint32(nil, 1)) // seqid
		// emitBatch_args: field 1 (STRUCT, batch)
		p.Write([]byte{0x0c, 0x00, 0x01})
		// Batch.Process: field 1 (STRUCT)
		p.Write([]byte{0x0c, 0x00, 0x01})
		// Process.serviceName: field 1 (STRING), length 100,000,000
		p.Write([]byte{0x0b, 0x00, 0x01})
		p.Write(binary.BigEndian.AppendUint32(nil, oversizedStrLen))
		return p.Bytes()
	}

	buildCompactPayload := func() []byte {
		var p bytes.Buffer
		// TCompactProtocol message header: protocol ID (0x82), ONEWAY (4<<5) | version (1) = 0x81
		p.Write([]byte{0x82, 0x81})
		p.WriteByte(0x01) // seqid varint 1
		p.WriteByte(byte(len("emitBatch")))
		p.WriteString("emitBatch")
		// emitBatch_args: field delta +1, type STRUCT (12) -> 0x1c
		p.WriteByte(0x1c)
		// Batch.Process: field delta +1, type STRUCT (12) -> 0x1c
		p.WriteByte(0x1c)
		// Process.serviceName: field delta +1, type BINARY (8) -> 0x18
		p.WriteByte(0x18)
		// Length varint: 100,000,000
		var varintBuf [binary.MaxVarintLen64]byte
		n := binary.PutUvarint(varintBuf[:], oversizedStrLen)
		p.Write(varintBuf[:n])
		return p.Bytes()
	}

	tests := []struct {
		name    string
		binary  bool
		payload []byte
	}{
		{
			name:    "binary",
			binary:  true,
			payload: buildBinaryPayload(),
		},
		{
			name:    "compact",
			binary:  false,
			payload: buildCompactPayload(),
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			addr := testutil.GetAvailableLocalNetworkAddress(t, "udp")
			udpCfg := defaultServerConfigUDP()
			udpCfg.Workers = 1
			protoCfg := ProtocolUDP{
				Endpoint:        addr,
				ServerConfigUDP: udpCfg,
			}
			var cfg Protocols
			if tc.binary {
				cfg.ThriftBinaryUDP = configoptional.Some(protoCfg)
			} else {
				cfg.ThriftCompactUDP = configoptional.Some(protoCfg)
			}

			core, recorded := observer.New(zapcore.ErrorLevel)
			sink := new(consumertest.TracesSink)
			set := receivertest.NewNopSettings(metadata.Type)
			set.Logger = zap.New(core)
			jr, err := newJaegerReceiver(jaegerAgent, cfg, sink, set)
			require.NoError(t, err)
			require.NoError(t, jr.Start(t.Context(), componenttest.NewNopHost()))
			t.Cleanup(func() { require.NoError(t, jr.Shutdown(t.Context())) })

			conn, err := net.Dial("udp", addr)
			require.NoError(t, err)
			defer conn.Close()

			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)

			_, err = conn.Write(tc.payload)
			require.NoError(t, err)

			// Follow up with a valid batch so we know the single worker has finished
			// processing the oversized datagram and the receiver is still healthy.
			jexp, err := newClientUDP(addr, tc.binary)
			require.NoError(t, err)
			td := generateTraceData()
			for _, b := range jaeger.ProtoFromTraces(td) {
				require.NoError(t, jexp.EmitBatch(t.Context(), modelToThrift(b)))
			}
			require.Eventually(t, func() bool {
				return sink.SpanCount() > 0
			}, 5*time.Second, 5*time.Millisecond)

			runtime.ReadMemStats(&after)

			const allocLimit = 10 * 1024 * 1024
			assert.Less(t, after.TotalAlloc-before.TotalAlloc, uint64(allocLimit),
				"UDP Thrift decoder allocated based on the wire-declared size")

			entries := recorded.FilterMessage("Processor failed").All()
			require.NotEmpty(t, entries, "expected oversized datagram to be rejected by Thrift processor")
			assert.Contains(t, entries[0].ContextMap()["error"], "size exceeded max allowed")
		})
	}
}

func TestUDPThriftConfig(t *testing.T) {
	assert.Equal(t, int32(defaultMaxPacketSize), udpThriftConfig(0).MaxMessageSize)
	assert.Equal(t, int32(defaultMaxPacketSize), udpThriftConfig(-1).MaxMessageSize)
	assert.Equal(t, int32(16384), udpThriftConfig(16384).MaxMessageSize)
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
