// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package otelarrowreceiver

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"runtime/pprof"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	arrowpb "github.com/open-telemetry/otel-arrow/go/api/experimental/arrow/v1"
	arrowRecord "github.com/open-telemetry/otel-arrow/go/pkg/otel/arrow_record"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/client"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/config/configauth"
	"go.opentelemetry.io/collector/config/configgrpc"
	"go.opentelemetry.io/collector/config/confignet"
	"go.opentelemetry.io/collector/config/configoptional"
	"go.opentelemetry.io/collector/config/configtls"
	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/extension"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/collector/pdata/ptrace/ptraceotlp"
	"go.opentelemetry.io/collector/receiver"
	"go.opentelemetry.io/collector/receiver/receivertest"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/sdk/metric/metricdata/metricdatatest"
	"go.uber.org/mock/gomock"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
	"golang.org/x/net/http2/hpack"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/connectivity"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/otelarrow/testdata"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/otelarrow/testutil"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/otelarrowreceiver/internal/arrow/mock"
	componentmetadata "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/otelarrowreceiver/internal/metadata"
)

const otlpReceiverName = "receiver_test"

var testReceiverID = component.NewIDWithName(componentmetadata.Type, otlpReceiverName)

func TestGRPCNewPortAlreadyUsed(t *testing.T) {
	addr := testutil.GetAvailableLocalAddress(t)
	ln, err := net.Listen("tcp", addr)
	require.NoError(t, err, "failed to listen on %q: %v", addr, err)
	t.Cleanup(func() {
		assert.NoError(t, ln.Close())
	})
	tt := componenttest.NewNopTelemetrySettings()
	r := newGRPCReceiver(t, addr, tt, consumertest.NewNop(), consumertest.NewNop())
	require.NotNil(t, r)

	require.Error(t, r.Start(t.Context(), componenttest.NewNopHost()))
}

// TestOTelArrowReceiverGRPCTracesIngestTest checks that the gRPC trace receiver
// is returning the proper response (return and metrics) when the next consumer
// in the pipeline reports error. The test changes the responses returned by the
// next trace consumer, checks if data was passed down the pipeline and if
// proper metrics were recorded. It also uses all endpoints supported by the
// trace receiver.
func TestOTelArrowReceiverGRPCTracesIngestTest(t *testing.T) {
	type ingestionStateTest struct {
		okToIngest   bool
		expectedCode codes.Code
	}

	expectedReceivedBatches := 2
	ingestionStates := []ingestionStateTest{
		{
			okToIngest:   true,
			expectedCode: codes.OK,
		},
		{
			okToIngest:   false,
			expectedCode: codes.Unavailable,
		},
		{
			okToIngest:   true,
			expectedCode: codes.OK,
		},
	}

	addr := testutil.GetAvailableLocalAddress(t)
	td := testdata.GenerateTraces(1)

	tt := componenttest.NewTelemetry()
	t.Cleanup(func() { require.NoError(t, tt.Shutdown(context.Background())) }) //nolint:usetesting

	sink := &errOrSinkConsumer{TracesSink: new(consumertest.TracesSink)}

	ocr := newGRPCReceiver(t, addr, tt.NewTelemetrySettings(), sink, nil)
	require.NotNil(t, ocr)
	require.NoError(t, ocr.Start(t.Context(), componenttest.NewNopHost()))
	t.Cleanup(func() { require.NoError(t, ocr.Shutdown(context.Background())) }) //nolint:usetesting

	cc, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	defer func() {
		assert.NoError(t, cc.Close())
	}()

	for _, ingestionState := range ingestionStates {
		if ingestionState.okToIngest {
			sink.SetConsumeError(nil)
		} else {
			sink.SetConsumeError(errors.New("consumer error"))
		}

		_, err = ptraceotlp.NewGRPCClient(cc).Export(t.Context(), ptraceotlp.NewExportRequestFromTraces(td))
		errStatus, ok := status.FromError(err)
		require.True(t, ok)
		assert.Equal(t, ingestionState.expectedCode, errStatus.Code())
	}

	require.Len(t, sink.AllTraces(), expectedReceivedBatches)

	expectedIngestionBlockedRPCs := 1

	got, err := tt.GetMetric("otelcol_receiver_accepted_spans")
	assert.NoError(t, err)
	metricdatatest.AssertEqual(t,
		metricdata.Metrics{
			Name:        "otelcol_receiver_accepted_spans",
			Description: "Number of spans successfully pushed into the pipeline. [Alpha]",
			Unit:        "{span}",
			Data: metricdata.Sum[int64]{
				Temporality: metricdata.CumulativeTemporality,
				IsMonotonic: true,
				DataPoints: []metricdata.DataPoint[int64]{
					{
						Attributes: attribute.NewSet(
							attribute.String("receiver", testReceiverID.String()),
							attribute.String("transport", "grpc"),
						),
						Value: int64(expectedReceivedBatches),
					},
				},
			},
		}, got, metricdatatest.IgnoreTimestamp(), metricdatatest.IgnoreExemplars())

	got, err = tt.GetMetric("otelcol_receiver_refused_spans")
	assert.NoError(t, err)
	metricdatatest.AssertEqual(t,
		metricdata.Metrics{
			Name:        "otelcol_receiver_refused_spans",
			Description: "Number of spans that could not be pushed into the pipeline. [Alpha]",
			Unit:        "{span}",
			Data: metricdata.Sum[int64]{
				Temporality: metricdata.CumulativeTemporality,
				IsMonotonic: true,
				DataPoints: []metricdata.DataPoint[int64]{
					{
						Attributes: attribute.NewSet(
							attribute.String("receiver", testReceiverID.String()),
							attribute.String("transport", "grpc"),
						),
						Value: int64(expectedIngestionBlockedRPCs),
					},
				},
			},
		}, got, metricdatatest.IgnoreTimestamp(), metricdatatest.IgnoreExemplars())
}

func TestGRPCInvalidTLSCredentials(t *testing.T) {
	cfg := &Config{
		Protocols: Protocols{
			GRPC: configgrpc.ServerConfig{
				NetAddr: confignet.AddrConfig{
					Endpoint:  testutil.GetAvailableLocalAddress(t),
					Transport: confignet.TransportTypeTCP,
				},
				TLS: configoptional.Some(configtls.ServerConfig{
					Config: configtls.Config{
						CertFile: "willfail",
					},
				}),
			},
		},
	}

	r, err := NewFactory().CreateTraces(
		t.Context(),
		receivertest.NewNopSettings(componentmetadata.Type),
		cfg,
		consumertest.NewNop(),
	)

	require.NoError(t, err)
	assert.NotNil(t, r)

	assert.EqualError(t,
		r.Start(t.Context(), componenttest.NewNopHost()),
		`failed to load TLS config: failed to load TLS cert and key: for auth via TLS, provide both certificate and key, or neither`)
}

func TestGRPCMaxRecvSize(t *testing.T) {
	addr := testutil.GetAvailableLocalAddress(t)
	sink := new(consumertest.TracesSink)

	factory := NewFactory()
	cfg := factory.CreateDefaultConfig().(*Config)
	cfg.Protocols.GRPC.NetAddr.Endpoint = addr
	tt := componenttest.NewNopTelemetrySettings()
	ocr := newReceiver(t, factory, tt, cfg, testReceiverID, sink, nil)

	require.NotNil(t, ocr)
	require.NoError(t, ocr.Start(t.Context(), componenttest.NewNopHost()))

	cc, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)

	td := testdata.GenerateTraces(50000)
	require.Error(t, exportTraces(cc, td))
	assert.NoError(t, cc.Close())
	require.NoError(t, ocr.Shutdown(t.Context()))

	cfg.Protocols.GRPC.MaxRecvMsgSizeMiB = 100

	ocr = newReceiver(t, factory, tt, cfg, testReceiverID, sink, nil)

	require.NotNil(t, ocr)
	require.NoError(t, ocr.Start(t.Context(), componenttest.NewNopHost()))
	t.Cleanup(func() { require.NoError(t, ocr.Shutdown(context.Background())) }) //nolint:usetesting

	cc, err = grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	defer func() {
		assert.NoError(t, cc.Close())
	}()

	td = testdata.GenerateTraces(50000)
	require.NoError(t, exportTraces(cc, td))
	require.Len(t, sink.AllTraces(), 1)
	assert.Equal(t, td, sink.AllTraces()[0])
}

func newGRPCReceiver(t *testing.T, endpoint string, settings component.TelemetrySettings, tc consumer.Traces, mc consumer.Metrics) component.Component {
	factory := NewFactory()
	cfg := factory.CreateDefaultConfig().(*Config)
	cfg.Protocols.GRPC.NetAddr.Endpoint = endpoint
	return newReceiver(t, factory, settings, cfg, testReceiverID, tc, mc)
}

func newReceiver(t *testing.T, factory receiver.Factory, settings component.TelemetrySettings, cfg *Config, id component.ID, tc consumer.Traces, mc consumer.Metrics) component.Component {
	set := receivertest.NewNopSettings(componentmetadata.Type)
	set.TelemetrySettings = settings
	set.ID = id
	var r component.Component
	var err error
	if tc != nil {
		r, err = factory.CreateTraces(t.Context(), set, cfg, tc)
		require.NoError(t, err)
	}
	if mc != nil {
		r, err = factory.CreateMetrics(t.Context(), set, cfg, mc)
		require.NoError(t, err)
	}
	return r
}

type senderFunc func(td ptrace.Traces)

func TestStandardShutdown(t *testing.T) {
	endpointGrpc := testutil.GetAvailableLocalAddress(t)

	nextSink := new(consumertest.TracesSink)

	// Create OTelArrow receiver
	factory := NewFactory()
	cfg := factory.CreateDefaultConfig().(*Config)
	cfg.Protocols.GRPC.NetAddr.Endpoint = endpointGrpc
	set := receivertest.NewNopSettings(componentmetadata.Type)
	set.ID = testReceiverID
	r, err := NewFactory().CreateTraces(
		t.Context(),
		set,
		cfg,
		nextSink,
	)
	require.NoError(t, err)
	require.NotNil(t, r)
	require.NoError(t, r.Start(t.Context(), componenttest.NewNopHost()))

	conn, err := grpc.NewClient(endpointGrpc, grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	defer conn.Close()

	doneSignalGrpc := make(chan bool)

	senderGrpc := func(td ptrace.Traces) {
		// Ignore error, may be executed after the receiver shutdown.
		_ = exportTraces(conn, td)
	}

	// Send traces to the receiver until we signal via done channel, and then
	// send one more trace after that.
	go generateTraces(senderGrpc, doneSignalGrpc)

	// Wait until the receiver outputs anything to the sink.
	assert.Eventually(t, func() bool {
		return nextSink.SpanCount() > 0
	}, time.Second, 10*time.Millisecond)

	// Now shutdown the receiver, while continuing sending traces to it.
	ctx, cancelFn := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancelFn()
	err = r.Shutdown(ctx)
	assert.NoError(t, err)

	// Remember how many spans the sink received. This number should not change after this
	// point because after Shutdown() returns the component is not allowed to produce
	// any more data.
	sinkSpanCountAfterShutdown := nextSink.SpanCount()

	// Now signal to generateTraces to exit the main generation loop, then send
	// one more trace and stop.
	doneSignalGrpc <- true

	// Wait until all follow up traces are sent.
	<-doneSignalGrpc

	// The last, additional trace should not be received by sink, so the number of spans in
	// the sink should not change.
	assert.Equal(t, sinkSpanCountAfterShutdown, nextSink.SpanCount())
}

func TestOTelArrowShutdown(t *testing.T) {
	// In the cooperative test, the client calls CloseSend() with no
	// keepalive set.  In the non-cooperative case, the keepalive ends
	// the stream.
	for _, cooperative := range []bool{true, false} {
		t.Run(fmt.Sprint("cooperative=", cooperative), func(t *testing.T) {
			ctx := t.Context()

			endpointGrpc := testutil.GetAvailableLocalAddress(t)

			nextSink := new(consumertest.TracesSink)

			// Create OTelArrow receiver
			factory := NewFactory()
			cfg := factory.CreateDefaultConfig().(*Config)
			cfg.Protocols.GRPC.Keepalive = configoptional.Some(configgrpc.KeepaliveServerConfig{
				ServerParameters: configoptional.None[configgrpc.KeepaliveServerParameters](),
			})
			if !cooperative {
				cfg.Protocols.GRPC.Keepalive.Get().ServerParameters = configoptional.Some(configgrpc.KeepaliveServerParameters{
					MaxConnectionAge:      time.Second,
					MaxConnectionAgeGrace: 5 * time.Second,
				})
			}
			cfg.Protocols.GRPC.NetAddr.Endpoint = endpointGrpc
			set := receivertest.NewNopSettings(componentmetadata.Type)
			core, obslogs := observer.New(zapcore.DebugLevel)
			set.Logger = zap.New(core)

			set.ID = testReceiverID
			r, err := NewFactory().CreateTraces(
				ctx,
				set,
				cfg,
				nextSink,
			)
			require.NoError(t, err)
			require.NotNil(t, r)
			require.NoError(t, r.Start(t.Context(), componenttest.NewNopHost()))

			conn, err := grpc.NewClient(endpointGrpc, grpc.WithTransportCredentials(insecure.NewCredentials()))
			require.NoError(t, err)
			defer func() {
				require.NoError(t, conn.Close())
			}()

			client := arrowpb.NewArrowTracesServiceClient(conn)
			stream, err := client.ArrowTraces(ctx, grpc.WaitForReady(true))
			require.NoError(t, err)
			producer := arrowRecord.NewProducer()

			start := time.Now()

			// Send traces to the receiver until we signal.
			go func() {
				for time.Since(start) < 5*time.Second {
					td := testdata.GenerateTraces(1)
					batch, batchErr := producer.BatchArrowRecordsFromTraces(td)
					assert.NoError(t, batchErr)
					assert.NoError(t, stream.Send(batch))
				}

				if cooperative {
					assert.NoError(t, stream.CloseSend())
				}
			}()

			var recvWG sync.WaitGroup

			// Receive batch responses. See the comment on
			// https://pkg.go.dev/google.golang.org/grpc#ClientConn.NewStream
			// to explain why this must be done.  We do not use the
			// return value, this just avoids leaking the stream context,
			// which can otherwise hang this test.
			recvWG.Go(func() {
				for {
					if _, recvErr := stream.Recv(); recvErr == nil {
						continue
					}
					break
				}
			})

			// Wait until the receiver outputs anything to the sink.
			assert.Eventually(t, func() bool {
				return nextSink.SpanCount() > 0
			}, time.Second, 10*time.Millisecond)

			// Now shutdown the receiver, while continuing sending traces to it.
			// Note that gRPC GracefulShutdown() does not actually use the context
			// for cancelation.
			err = r.Shutdown(t.Context())
			assert.NoError(t, err)

			// recvWG ensures the stream has been read before the test exits.
			recvWG.Wait()

			// Remember how many spans the sink received. This number should not change after this
			// point because after Shutdown() returns the component is not allowed to produce
			// any more data.
			sinkSpanCountAfterShutdown := nextSink.SpanCount()

			// The last, additional trace should not be received by sink, so the number of spans in
			// the sink should not change.
			assert.Equal(t, sinkSpanCountAfterShutdown, nextSink.SpanCount())

			// Verify the recv side observed the stream ending.
			//
			// In cooperative mode, the client called CloseSend() so the
			// server-side Recv() returns io.EOF and we expect the Debug
			// "arrow stream shutdown" log with message="EOF".
			//
			// In non-cooperative mode the gRPC server's MaxConnectionAge
			// keepalive forces the transport closed.  Depending on
			// platform/timing the resulting Recv() error may be a
			// Canceled status (logged as "arrow stream shutdown") or a
			// transport-closing status such as Unavailable (logged as
			// "arrow stream error").  Either is a valid outcome of this
			// shutdown path; we just verify the recv side reported a
			// stream-ending event.
			var shutdownLog, errorLog *observer.LoggedEntry
			allLogs := obslogs.All()
			for i := range allLogs {
				switch allLogs[i].Message {
				case "arrow stream shutdown":
					if shutdownLog == nil {
						shutdownLog = &allLogs[i]
					}
				case "arrow stream error":
					if errorLog == nil {
						errorLog = &allLogs[i]
					}
				}
			}
			fieldString := func(entry *observer.LoggedEntry, key string) string {
				for _, f := range entry.Context {
					if f.Key == key {
						return f.String
					}
				}
				return ""
			}
			fieldInt := func(entry *observer.LoggedEntry, key string) int64 {
				for _, f := range entry.Context {
					if f.Key == key {
						return f.Integer
					}
				}
				return 0
			}
			if cooperative {
				if assert.NotNil(t, shutdownLog, "expected 'arrow stream shutdown' log") {
					assert.Equal(t, "EOF", fieldString(shutdownLog, "message"))
					assert.Equal(t, "recv", fieldString(shutdownLog, "where"))
				}
			} else {
				switch {
				case shutdownLog != nil:
					assert.Equal(t, "recv", fieldString(shutdownLog, "where"))
				case errorLog != nil:
					assert.Equal(t, "recv", fieldString(errorLog, "where"))
					assert.Equal(t, int64(codes.Unavailable), fieldInt(errorLog, "code"),
						"unexpected gRPC code on recv-side stream error")
				default:
					assert.Fail(t, "expected one of 'arrow stream shutdown' or 'arrow stream error' log")
				}
			}
		})
	}
}

// generateTraces originates from the OTLP receiver "standard" shutdown test.
func generateTraces(senderFn senderFunc, doneSignal chan bool) {
	// Continuously generate spans until signaled to stop.
loop:
	for {
		select {
		case <-doneSignal:
			break loop
		default:
		}
		senderFn(testdata.GenerateTraces(1))
	}

	// After getting the signal to stop, send one more span and then
	// finally stop. We should never receive this last span.
	senderFn(testdata.GenerateTraces(1))

	// Indicate that we are done.
	close(doneSignal)
}

func exportTraces(cc *grpc.ClientConn, td ptrace.Traces) error {
	acc := ptraceotlp.NewGRPCClient(cc)
	req := ptraceotlp.NewExportRequestFromTraces(td)
	_, err := acc.Export(context.Background(), req)

	return err
}

type errOrSinkConsumer struct {
	*consumertest.TracesSink
	*consumertest.MetricsSink
	mu           sync.Mutex
	consumeError error // to be returned by ConsumeTraces, if set
}

// SetConsumeError sets an error that will be returned by the Consume function.
func (esc *errOrSinkConsumer) SetConsumeError(err error) {
	esc.mu.Lock()
	defer esc.mu.Unlock()
	esc.consumeError = err
}

func (*errOrSinkConsumer) Capabilities() consumer.Capabilities {
	return consumer.Capabilities{MutatesData: false}
}

// ConsumeTraces stores traces to this sink.
func (esc *errOrSinkConsumer) ConsumeTraces(ctx context.Context, td ptrace.Traces) error {
	esc.mu.Lock()
	defer esc.mu.Unlock()

	if esc.consumeError != nil {
		return esc.consumeError
	}

	return esc.TracesSink.ConsumeTraces(ctx, td)
}

// ConsumeMetrics stores metrics to this sink.
func (esc *errOrSinkConsumer) ConsumeMetrics(ctx context.Context, md pmetric.Metrics) error {
	esc.mu.Lock()
	defer esc.mu.Unlock()

	if esc.consumeError != nil {
		return esc.consumeError
	}

	return esc.MetricsSink.ConsumeMetrics(ctx, md)
}

// Reset deletes any stored in the sinks, resets error to nil.
func (esc *errOrSinkConsumer) Reset() {
	esc.mu.Lock()
	defer esc.mu.Unlock()

	esc.consumeError = nil
	if esc.TracesSink != nil {
		esc.TracesSink.Reset()
	}
	if esc.MetricsSink != nil {
		esc.MetricsSink.Reset()
	}
}

type tracesSinkWithMetadata struct {
	consumertest.TracesSink

	lock sync.Mutex
	mds  []client.Metadata
}

func (ts *tracesSinkWithMetadata) ConsumeTraces(ctx context.Context, td ptrace.Traces) error {
	info := client.FromContext(ctx)
	ts.lock.Lock()
	defer ts.lock.Unlock()
	ts.mds = append(ts.mds, info.Metadata)
	return ts.TracesSink.ConsumeTraces(ctx, td)
}

func (ts *tracesSinkWithMetadata) Metadatas() []client.Metadata {
	ts.lock.Lock()
	defer ts.lock.Unlock()
	return ts.mds
}

type anyStreamClient interface {
	Send(*arrowpb.BatchArrowRecords) error
	Recv() (*arrowpb.BatchStatus, error)
	grpc.ClientStream
}

func TestGRPCArrowReceiver(t *testing.T) {
	addr := testutil.GetAvailableLocalAddress(t)
	sink := new(tracesSinkWithMetadata)

	factory := NewFactory()
	cfg := factory.CreateDefaultConfig().(*Config)
	cfg.Protocols.GRPC.NetAddr.Endpoint = addr
	cfg.Protocols.GRPC.IncludeMetadata = true
	id := component.NewID(componentmetadata.Type)
	tt := componenttest.NewNopTelemetrySettings()
	ocr := newReceiver(t, factory, tt, cfg, id, sink, nil)

	require.NotNil(t, ocr)
	require.NoError(t, ocr.Start(t.Context(), componenttest.NewNopHost()))

	cc, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	var stream anyStreamClient
	client := arrowpb.NewArrowTracesServiceClient(cc)
	stream, err = client.ArrowTraces(ctx, grpc.WaitForReady(true))
	require.NoError(t, err)
	producer := arrowRecord.NewProducer()

	var headerBuf bytes.Buffer
	hpd := hpack.NewEncoder(&headerBuf)

	var expectTraces []ptrace.Traces
	var expectMDs []metadata.MD

	// Repeatedly send traces via arrow. Set the expected traces
	// metadata to receive.
	for i := range 10 {
		td := testdata.GenerateTraces(2)
		expectTraces = append(expectTraces, td)

		headerBuf.Reset()
		err := hpd.WriteField(hpack.HeaderField{
			Name:  "seq",
			Value: strconv.Itoa(i),
		})
		require.NoError(t, err)
		err = hpd.WriteField(hpack.HeaderField{
			Name:  "test",
			Value: "value",
		})
		require.NoError(t, err)
		expectMDs = append(expectMDs, metadata.MD{
			"seq":  []string{strconv.Itoa(i)},
			"test": []string{"value"},
		})

		batch, err := producer.BatchArrowRecordsFromTraces(td)
		require.NoError(t, err)

		batch.Headers = headerBuf.Bytes()

		err = stream.Send(batch)

		require.NoError(t, err)

		resp, err := stream.Recv()
		require.NoError(t, err)
		require.Equal(t, batch.BatchId, resp.BatchId)
		require.Equal(t, arrowpb.StatusCode_OK, resp.StatusCode)
	}

	assert.NoError(t, cc.Close())
	require.NoError(t, ocr.Shutdown(t.Context()))

	assert.Equal(t, expectTraces, sink.AllTraces())

	assert.Len(t, sink.Metadatas(), len(expectMDs))
	// gRPC adds its own metadata keys, so we check for only the
	// expected ones below:
	for idx := range expectMDs {
		for key, vals := range expectMDs[idx] {
			require.Equal(t, vals, sink.Metadatas()[idx].Get(key), "for key %s", key)
		}
	}
}

type hostWithExtensions struct {
	component.Host
	exts map[component.ID]component.Component
}

func newHostWithExtensions(exts map[component.ID]component.Component) component.Host {
	return &hostWithExtensions{
		Host: componenttest.NewNopHost(),
		exts: exts,
	}
}

func (h *hostWithExtensions) GetExtensions() map[component.ID]component.Component {
	return h.exts
}

func newTestAuthExtension(t *testing.T, authFunc func(ctx context.Context, hdrs map[string][]string) (context.Context, error)) extension.Extension {
	ctrl := gomock.NewController(t)
	as := mock.NewMockServer(ctrl)
	as.EXPECT().Authenticate(gomock.Any(), gomock.Any()).AnyTimes().DoAndReturn(authFunc)
	return as
}

func TestGRPCArrowReceiverAuth(t *testing.T) {
	addr := testutil.GetAvailableLocalAddress(t)
	sink := new(tracesSinkWithMetadata)

	authID := component.NewID(component.MustNewType("testauth"))

	factory := NewFactory()
	cfg := factory.CreateDefaultConfig().(*Config)
	cfg.Protocols.GRPC.NetAddr.Endpoint = addr
	cfg.Protocols.GRPC.IncludeMetadata = true
	cfg.Protocols.GRPC.Auth = configoptional.Some(configauth.Config{
		AuthenticatorID: authID,
	})
	id := component.NewID(componentmetadata.Type)
	tt := componenttest.NewNopTelemetrySettings()
	ocr := newReceiver(t, factory, tt, cfg, id, sink, nil)

	require.NotNil(t, ocr)

	const errorString = "very much not authorized"

	type inStreamCtx struct{}

	host := newHostWithExtensions(
		map[component.ID]component.Component{
			authID: newTestAuthExtension(t, func(ctx context.Context, _ map[string][]string) (context.Context, error) {
				if ctx.Value(inStreamCtx{}) != nil {
					return ctx, errors.New(errorString)
				}
				return context.WithValue(ctx, inStreamCtx{}, t), nil
			}),
		},
	)

	require.NoError(t, ocr.Start(t.Context(), host))

	cc, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	client := arrowpb.NewArrowTracesServiceClient(cc)
	stream, err := client.ArrowTraces(ctx, grpc.WaitForReady(true))
	require.NoError(t, err)
	producer := arrowRecord.NewProducer()

	// Repeatedly send traces via arrow. Expect an auth error.
	for range 10 {
		td := testdata.GenerateTraces(2)

		batch, err := producer.BatchArrowRecordsFromTraces(td)
		require.NoError(t, err)

		err = stream.Send(batch)
		require.NoError(t, err)

		resp, err := stream.Recv()
		require.NoError(t, err)
		// The stream has to be successful to get this far.  The
		// authenticator fails every data item:
		require.Equal(t, batch.BatchId, resp.BatchId)
		require.Equal(t, arrowpb.StatusCode_UNAUTHENTICATED, resp.StatusCode)
		require.Contains(t, resp.StatusMessage, errorString)
	}

	assert.NoError(t, cc.Close())
	require.NoError(t, ocr.Shutdown(t.Context()))

	assert.Empty(t, sink.AllTraces())
}

func TestConcurrentArrowReceiver(t *testing.T) {
	addr := testutil.GetAvailableLocalAddress(t)
	sink := new(tracesSinkWithMetadata)

	factory := NewFactory()
	cfg := factory.CreateDefaultConfig().(*Config)
	cfg.Protocols.GRPC.NetAddr.Endpoint = addr
	cfg.Protocols.GRPC.IncludeMetadata = true
	id := component.NewID(componentmetadata.Type)
	tt := componenttest.NewNopTelemetrySettings()
	ocr := newReceiver(t, factory, tt, cfg, id, sink, nil)

	require.NotNil(t, ocr)
	require.NoError(t, ocr.Start(t.Context(), componenttest.NewNopHost()))

	cc, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	const itemsPerStream = 10
	const numStreams = 5

	var wg sync.WaitGroup
	wg.Add(numStreams)

	for range numStreams {
		go func() {
			defer wg.Done()

			client := arrowpb.NewArrowTracesServiceClient(cc)
			stream, err := client.ArrowTraces(ctx, grpc.WaitForReady(true))
			assert.NoError(t, err)
			producer := arrowRecord.NewProducer()

			var headerBuf bytes.Buffer
			hpd := hpack.NewEncoder(&headerBuf)

			// Repeatedly send traces via arrow. Set the expected traces
			// metadata to receive.
			for i := range itemsPerStream {
				td := testdata.GenerateTraces(2)

				headerBuf.Reset()
				err := hpd.WriteField(hpack.HeaderField{
					Name:  "seq",
					Value: strconv.Itoa(i),
				})
				assert.NoError(t, err)

				batch, err := producer.BatchArrowRecordsFromTraces(td)
				assert.NoError(t, err)

				batch.Headers = headerBuf.Bytes()

				err = stream.Send(batch)

				assert.NoError(t, err)

				resp, err := stream.Recv()
				assert.NoError(t, err)
				assert.Equal(t, batch.BatchId, resp.BatchId)
				assert.Equal(t, arrowpb.StatusCode_OK, resp.StatusCode)
			}
		}()
	}
	wg.Wait()

	assert.NoError(t, cc.Close())
	require.NoError(t, ocr.Shutdown(t.Context()))

	counts := make([]int, itemsPerStream)

	// Two spans per stream/item.
	require.Equal(t, itemsPerStream*numStreams*2, sink.SpanCount())
	require.Len(t, sink.Metadatas(), itemsPerStream*numStreams)

	for _, md := range sink.Metadatas() {
		val, err := strconv.Atoi(md.Get("seq")[0])
		require.NoError(t, err)
		counts[val]++
	}

	for i := range itemsPerStream {
		require.Equal(t, numStreams, counts[i])
	}
}

// TestOTelArrowHalfOpenShutdown checks that canceling a client that never
// reads responses releases a blocked server send and lets shutdown finish.
func TestOTelArrowHalfOpenShutdown(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	endpointGrpc := testutil.GetAvailableLocalAddress(t)
	const responseWindow = 64 << 10
	conn, err := grpc.NewClient(endpointGrpc,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithStaticStreamWindowSize(responseWindow),
	)
	require.NoError(t, err)
	defer func() {
		assert.NoError(t, conn.Close())
	}()

	firstBatch := make(chan struct{})
	var consumed atomic.Bool
	// Large status messages exhaust the client's receive window and the
	// server's write quota after only a few batches.
	responseErr := status.Error(codes.Unavailable, strings.Repeat("x", 4*responseWindow))
	nextSink, err := consumer.NewTraces(func(context.Context, ptrace.Traces) error {
		if !consumed.Swap(true) {
			close(firstBatch)
			return nil
		}
		return responseErr
	})
	require.NoError(t, err)
	factory := NewFactory()
	cfg := factory.CreateDefaultConfig().(*Config)
	cfg.Protocols.GRPC.Keepalive = configoptional.None[configgrpc.KeepaliveServerConfig]()
	cfg.Protocols.GRPC.NetAddr.Endpoint = endpointGrpc
	set := receivertest.NewNopSettings(componentmetadata.Type)
	set.ID = testReceiverID
	r, err := factory.CreateTraces(ctx, set, cfg, nextSink)
	require.NoError(t, err)
	require.NoError(t, r.Start(t.Context(), componenttest.NewNopHost()))

	shutdown := make(chan error, 1)
	startShutdown := sync.OnceFunc(func() {
		go func() {
			shutdown <- r.Shutdown(t.Context())
		}()
	})
	defer func() {
		cancel()
		startShutdown()
		select {
		case shutdownErr := <-shutdown:
			assert.NoError(t, shutdownErr)
		case <-time.After(30 * time.Second):
			t.Error("receiver did not shut down after stream cancellation")
		}
	}()

	client := arrowpb.NewArrowTracesServiceClient(conn)
	stream, err := client.ArrowTraces(ctx, grpc.WaitForReady(true))
	require.NoError(t, err)
	producer := arrowRecord.NewProducer()

	sender := make(chan error, 1)
	go func() {
		for ctx.Err() == nil {
			batch, batchErr := producer.BatchArrowRecordsFromTraces(testdata.GenerateTraces(1))
			if batchErr != nil {
				sender <- batchErr
				return
			}
			if sendErr := stream.Send(batch); sendErr != nil {
				sender <- sendErr
				return
			}
		}
		sender <- ctx.Err()
	}()
	defer func() {
		cancel()
		select {
		case sendErr := <-sender:
			assert.NoError(t, producer.Close())
			assert.True(t, errors.Is(sendErr, io.EOF) || errors.Is(sendErr, context.Canceled) || status.Code(sendErr) == codes.Canceled,
				"sender did not exit on cancellation: %v", sendErr)
		case <-time.After(30 * time.Second):
			t.Error("sender did not exit after stream cancellation")
		}
	}()

	select {
	case <-firstBatch:
	case <-ctx.Done():
		t.Fatal("receiver did not consume the first batch")
	}

	// With no client Recv calls, a send waiting for write quota stays
	// blocked until cancellation. Look for that wait in the Arrow sender.
	require.Eventually(t, func() bool {
		var stacks bytes.Buffer
		if profileErr := pprof.Lookup("goroutine").WriteTo(&stacks, 2); profileErr != nil {
			return false
		}
		for stack := range strings.SplitSeq(stacks.String(), "\n\n") {
			if strings.Contains(stack, "google.golang.org/grpc/internal/transport.(*writeQuota).get") &&
				strings.Contains(stack, "/internal/arrow.(*receiverStream).sendOne") {
				return true
			}
		}
		return false
	}, 20*time.Second, 10*time.Millisecond, "Arrow sender did not block on gRPC write quota")

	// Observe graceful shutdown entering drain before canceling the stream.
	require.Equal(t, connectivity.Ready, conn.GetState())
	startShutdown()
	require.True(t, conn.WaitForStateChange(ctx, connectivity.Ready), "client did not observe shutdown")
	require.NoError(t, ctx.Err())
	require.Empty(t, shutdown, "shutdown result already available at the pre-cancellation check")

	cancel()
}
