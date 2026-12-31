// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package kafkaclient

import (
	"context"
	"errors"
	"math/rand"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kfake"
	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/kmsg"
	"go.opentelemetry.io/collector/client"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componentstatus"
	"go.opentelemetry.io/collector/config/configopaque"
	"go.opentelemetry.io/collector/consumer/consumererror"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

var (
	_ component.Host           = (*statusRecorderHost)(nil)
	_ componentstatus.Reporter = (*statusRecorderHost)(nil)
)

// statusRecorderHost implements component.Host and componentstatus.Reporter so
// componentstatus.ReportStatus records events for tests.
type statusRecorderHost struct {
	mu     sync.Mutex
	events []*componentstatus.Event
}

func (*statusRecorderHost) GetExtensions() map[component.ID]component.Component {
	return nil
}

func (h *statusRecorderHost) Report(event *componentstatus.Event) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.events = append(h.events, event)
}

func (h *statusRecorderHost) snapshot() []*componentstatus.Event {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]*componentstatus.Event(nil), h.events...)
}

type statusStepKind int

const (
	statusStepConnect statusStepKind = iota
	statusStepDisconnect
)

// statusStep is one broker hook invocation used in table-driven tests.
type statusStep struct {
	kind statusStepKind
	meta kgo.BrokerMetadata
	err  error // connect outcome; ignored for disconnect
}

func (st statusStep) apply(r *StatusReporter) {
	switch st.kind {
	case statusStepConnect:
		r.OnBrokerConnect(st.meta, 0, nil, st.err)
	case statusStepDisconnect:
		r.OnBrokerDisconnect(st.meta, nil)
	}
}

type wantStatusEvent struct {
	status componentstatus.Status
	errIs  error // if nil, assert no error on the event (e.g. StatusOK)
}

func assertStatusEvents(t *testing.T, got []*componentstatus.Event, want []wantStatusEvent) {
	t.Helper()
	require.Len(t, got, len(want), "event count")
	for i := range want {
		assert.Equal(t, want[i].status, got[i].Status(), "event[%d] status", i)
		if want[i].errIs != nil {
			assert.ErrorIs(t, got[i].Err(), want[i].errIs, "event[%d] err", i)
		} else {
			assert.NoError(t, got[i].Err(), "event[%d] err", i)
		}
	}
}

// TestStatusReporter_ComponentStatus exercises broker hook → componentstatus
func TestStatusReporter_ComponentStatus(t *testing.T) {
	broker1 := kgo.BrokerMetadata{NodeID: 1, Host: "127.0.0.1", Port: 9092}
	broker2 := kgo.BrokerMetadata{NodeID: 2, Host: "127.0.0.2", Port: 9092}
	errRefused := errors.New("connection refused")
	errBroker2 := errors.New("broker 2 down")
	errUnreachable := errors.New("cluster unreachable")

	tests := []struct {
		name   string
		steps  []statusStep
		wantEv []wantStatusEvent
	}{
		{
			name:   "successful_connect_reports_OK",
			steps:  []statusStep{{kind: statusStepConnect, meta: broker1, err: nil}},
			wantEv: []wantStatusEvent{{status: componentstatus.StatusOK}},
		},
		{
			name:   "failed_connect_with_no_open_broker_reports_recoverable",
			steps:  []statusStep{{kind: statusStepConnect, meta: broker1, err: errRefused}},
			wantEv: []wantStatusEvent{{status: componentstatus.StatusRecoverableError, errIs: errRefused}},
		},
		{
			name: "failed_connect_suppressed_when_another_broker_connected",
			steps: []statusStep{
				{kind: statusStepConnect, meta: broker1, err: nil},
				{kind: statusStepConnect, meta: broker2, err: errBroker2},
			},
			wantEv: []wantStatusEvent{{status: componentstatus.StatusOK}},
		},
		{
			name: "disconnect_then_failed_connect_reports_recoverable",
			steps: []statusStep{
				{kind: statusStepConnect, meta: broker1, err: nil},
				{kind: statusStepDisconnect, meta: broker1},
				{kind: statusStepConnect, meta: broker1, err: errUnreachable},
			},
			wantEv: []wantStatusEvent{
				{status: componentstatus.StatusOK},
				{status: componentstatus.StatusRecoverableError, errIs: errUnreachable},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			host := &statusRecorderHost{}
			reporter := NewStatusReporter(host)

			for _, step := range tt.steps {
				step.apply(reporter)
			}

			assertStatusEvents(t, host.snapshot(), tt.wantEv)
		})
	}
}

func TestExportData_GroupsProduceErrors(t *testing.T) {
	client, err := kgo.NewClient(kgo.SeedBrokers("127.0.0.1:1"))
	require.NoError(t, err)
	t.Cleanup(client.Close)
	producer := NewFranzSyncProducer(client, nil, nil, 512, nil)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err = producer.ExportData(ctx, []*kgo.Record{
		{Topic: "logs"},
		{Topic: "logs"},
		{Topic: "metrics"},
	})
	require.Error(t, err)
	assert.ErrorIs(t, err, context.Canceled)
	assert.Contains(t, err.Error(), `error exporting to topic "logs": context canceled (2 records)`)
	assert.Contains(t, err.Error(), `error exporting to topic "metrics": context canceled`)
	assert.Len(t, strings.Split(err.Error(), "\n"), 2)
}

func TestExportData_MessageTooLarge(t *testing.T) {
	const (
		topic           = "test-topic"
		maxMessageBytes = 512
	)
	cluster, err := kfake.NewCluster(
		kfake.SeedTopics(1, topic),
		kfake.BrokerConfigs(map[string]string{"message.max.bytes": strconv.Itoa(maxMessageBytes)}),
	)
	require.NoError(t, err)
	t.Cleanup(cluster.Close)

	client, err := kgo.NewClient(
		kgo.SeedBrokers(cluster.ListenAddrs()...),
		kgo.ProducerBatchMaxBytes(4096),
	)
	require.NoError(t, err)
	t.Cleanup(client.Close)

	producer := NewFranzSyncProducer(client, nil, nil, maxMessageBytes, nil)
	// The records have different sizes, but together exceed the broker's batch
	// limit. The broker rejects the batch with the same reason for each record.
	randomValue := func(size int, seed int64) []byte {
		value := make([]byte, size)
		_, err := rand.New(rand.NewSource(seed)).Read(value)
		require.NoError(t, err)
		return value
	}
	records := []*kgo.Record{
		{Topic: topic, Value: randomValue(128, 1)},
		{Topic: topic, Value: randomValue(192, 2)},
		{Topic: topic, Value: randomValue(256, 3)},
	}

	err = producer.ExportData(t.Context(), records)
	require.Error(t, err)

	// Verify the grouped error is permanent, wraps MessageTooLarge, and counts
	// all records rejected for the same broker reason.
	assert.True(t, consumererror.IsPermanent(err), "expected permanent error")
	require.ErrorIs(t, err, kerr.MessageTooLarge, "expected MessageTooLarge error")
	assert.Contains(t, err.Error(), "(3 records)")
	assert.Len(t, strings.Split(err.Error(), "\n"), 1, "expected one grouped error")

	var msgTooLarge *MessageTooLargeError
	require.ErrorAs(t, err, &msgTooLarge)
	assert.Equal(t, len(records[0].Value), msgTooLarge.RecordBytes)
	assert.Equal(t, maxMessageBytes, msgTooLarge.MaxMessageBytes)
	assert.Contains(t, err.Error(), "record size")
	assert.Contains(t, err.Error(), "exceeds max")
}

// TestExportData_FailedTopicMetadataRegression tests that franz-go v1.22.5
// correctly handles metadata retention for topics that fail to load.
// The upstream fix is https://github.com/twmb/franz-go/commit/fcc195b951
func TestExportData_FailedTopicMetadataRegression(t *testing.T) {
	const validTopic = "valid-topic"
	cluster, err := kfake.NewCluster(kfake.SeedTopics(1, validTopic))
	require.NoError(t, err)
	t.Cleanup(cluster.Close)

	// Observe every Metadata request the client sends, recording the topic
	// names it asks for. The control function observes only and lets the
	// cluster handle the request normally.
	var (
		metaMu       sync.Mutex
		metaRequests [][]string
	)
	cluster.ControlKey(int16(kmsg.Metadata), func(req kmsg.Request) (kmsg.Response, error, bool) {
		cluster.KeepControl()
		mreq, ok := req.(*kmsg.MetadataRequest)
		if !ok {
			return nil, nil, false
		}
		topics := make([]string, 0, len(mreq.Topics))
		for _, topic := range mreq.Topics {
			if topic.Topic != nil {
				topics = append(topics, *topic.Topic)
			}
		}
		metaMu.Lock()
		metaRequests = append(metaRequests, topics)
		metaMu.Unlock()
		return nil, nil, false
	})

	kgoClient, err := kgo.NewClient(
		kgo.SeedBrokers(cluster.ListenAddrs()...),
		kgo.MetadataMinAge(10*time.Millisecond),
		kgo.MetadataMaxAge(50*time.Millisecond),
		kgo.UnknownTopicRetries(0),
	)
	require.NoError(t, err)
	t.Cleanup(kgoClient.Close)

	producer := NewFranzSyncProducer(kgoClient, nil, nil, 1024*1024, nil)

	// Produce to topics that do not exist and cannot be auto-created; every
	// record fails.
	badTopics := []string{"bad-1", "bad-2", "bad-3", "bad-4", "bad-5", "bad-6", "bad-7", "bad-8"}
	records := make([]*kgo.Record, 0, len(badTopics))
	for _, topic := range badTopics {
		records = append(records, &kgo.Record{Topic: topic, Value: []byte("test")})
	}
	err = producer.ExportData(t.Context(), records)
	require.Error(t, err)

	// A valid topic must keep working.
	require.NoError(t, producer.ExportData(t.Context(), []*kgo.Record{
		{Topic: validTopic, Value: []byte("test")},
	}))

	// Wait for at least one metadata refresh after the failures, then check
	// the most recent request: failed topics must not be requested again.
	// This validates that franz-go v1.22.5 correctly purges failed topics
	// from metadata tracking (upstream fix fcc195b951).
	metaMu.Lock()
	requestsBefore := len(metaRequests)
	metaMu.Unlock()
	require.Eventually(t, func() bool {
		metaMu.Lock()
		defer metaMu.Unlock()
		return len(metaRequests) > requestsBefore
	}, 10*time.Second, time.Millisecond)

	metaMu.Lock()
	latest := metaRequests[len(metaRequests)-1]
	metaMu.Unlock()
	for _, topic := range badTopics {
		assert.NotContains(t, latest, topic, "failed topic should not be in metadata requests after franz-go v1.22.5 fix")
	}
	assert.Contains(t, latest, validTopic, "valid topic should remain in metadata requests")
}

func TestPlannedPartitionContext(t *testing.T) {
	ctx := WithPlannedPartition(t.Context(), 3)
	partition, ok := PlannedPartition(ctx)
	require.True(t, ok)
	require.Equal(t, 3, partition)
}

func TestExportData_AttachesHeaders(t *testing.T) {
	const topic = "test-topic"
	cluster, err := kfake.NewCluster(kfake.SeedTopics(1, topic))
	require.NoError(t, err)
	t.Cleanup(cluster.Close)

	kgoClient, err := kgo.NewClient(kgo.SeedBrokers(cluster.ListenAddrs()...))
	require.NoError(t, err)
	t.Cleanup(kgoClient.Close)

	ctx := client.NewContext(t.Context(), client.Info{Metadata: client.NewMetadata(map[string][]string{
		"dynamic-key-ONLY": {"dynamic-value"},
		"shared-key":       {"dynamic-value-wins"},
	})})

	producer := NewFranzSyncProducer(kgoClient,
		[]string{"dynamic-key-ONLY", "shared-key"},
		[]RecordHeader{
			{Name: "static-key-ONLY", Value: configopaque.String("static-value")},
			{Name: "shared-key", Value: configopaque.String("static-value-override")},
		},
		1024*1024,
		nil,
	)

	records := []*kgo.Record{{Topic: topic, Value: []byte("test-payload")}}
	require.NoError(t, producer.ExportData(ctx, records))

	require.Len(t, records[0].Headers, 4)
	got := make(map[string]string, len(records[0].Headers))
	for _, h := range records[0].Headers {
		got[h.Key] = string(h.Value)
	}
	assert.Equal(t, map[string]string{
		"static-key-ONLY":  "static-value",
		"dynamic-key-ONLY": "dynamic-value",
		"shared-key":       "dynamic-value-wins",
	}, got)
}

func TestExportData_PropagateTraceContext(t *testing.T) {
	const topic = "test-topic"
	cluster, err := kfake.NewCluster(kfake.SeedTopics(1, topic))
	require.NoError(t, err)
	t.Cleanup(cluster.Close)

	kgoClient, err := kgo.NewClient(kgo.SeedBrokers(cluster.ListenAddrs()...))
	require.NoError(t, err)
	t.Cleanup(kgoClient.Close)

	newSpanContext := func(flags trace.TraceFlags, traceState string) trace.SpanContext {
		ts, err := trace.ParseTraceState(traceState)
		require.NoError(t, err)
		return trace.NewSpanContext(trace.SpanContextConfig{
			TraceID:    trace.TraceID{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16},
			SpanID:     trace.SpanID{1, 2, 3, 4, 5, 6, 7, 8},
			TraceFlags: flags,
			TraceState: ts,
		})
	}

	// Trace context headers from other sources, e.g. forwarded from an
	// upstream Kafka record, belong to a different trace. They are kept
	// unless a valid span is injected.
	upstreamHeaders := []kgo.RecordHeader{
		{Key: "static-key", Value: []byte("static-value")},
		{Key: "traceparent", Value: []byte("static-traceparent")},
		{Key: "tracestate", Value: []byte("upstream=state")},
		{Key: "metadata-key", Value: []byte("metadata-value")},
	}
	nonTraceHeaders := []kgo.RecordHeader{
		{Key: "static-key", Value: []byte("static-value")},
		{Key: "metadata-key", Value: []byte("metadata-value")},
	}

	for name, testcase := range map[string]struct {
		propagator  propagation.TextMapPropagator
		spanContext trace.SpanContext
		expected    []kgo.RecordHeader
	}{
		"no propagator": {
			propagator:  propagation.NewCompositeTextMapPropagator(),
			spanContext: newSpanContext(trace.FlagsSampled, ""),
			expected:    upstreamHeaders,
		},
		"without span": {
			propagator: propagation.TraceContext{},
			expected:   upstreamHeaders,
		},
		"with unsampled span": {
			propagator:  propagation.TraceContext{},
			spanContext: newSpanContext(0, ""),
			expected: append(slices.Clone(nonTraceHeaders),
				kgo.RecordHeader{Key: "traceparent", Value: []byte("00-0102030405060708090a0b0c0d0e0f10-0102030405060708-00")},
			),
		},
		"with sampled span": {
			propagator:  propagation.TraceContext{},
			spanContext: newSpanContext(trace.FlagsSampled, ""),
			expected: append(slices.Clone(nonTraceHeaders),
				kgo.RecordHeader{Key: "traceparent", Value: []byte("00-0102030405060708090a0b0c0d0e0f10-0102030405060708-01")},
			),
		},
		"with sampled span and tracestate": {
			propagator:  propagation.TraceContext{},
			spanContext: newSpanContext(trace.FlagsSampled, "vendor=value"),
			expected: append(slices.Clone(nonTraceHeaders),
				kgo.RecordHeader{Key: "tracestate", Value: []byte("vendor=value")},
				kgo.RecordHeader{Key: "traceparent", Value: []byte("00-0102030405060708090a0b0c0d0e0f10-0102030405060708-01")},
			),
		},
	} {
		t.Run(name, func(t *testing.T) {
			otel.SetTextMapPropagator(testcase.propagator)
			t.Cleanup(func() { otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator()) })

			producer := NewFranzSyncProducer(kgoClient,
				[]string{"tracestate", "metadata-key"},
				[]RecordHeader{
					{Name: "static-key", Value: configopaque.String("static-value")},
					{Name: "traceparent", Value: configopaque.String("static-traceparent")},
				},
				1024*1024,
				nil,
			)

			ctx := client.NewContext(t.Context(), client.Info{Metadata: client.NewMetadata(map[string][]string{
				"tracestate":   {"upstream=state"},
				"metadata-key": {"metadata-value"},
			})})
			ctx = trace.ContextWithSpanContext(ctx, testcase.spanContext)
			records := []*kgo.Record{{Topic: topic, Value: []byte("test-payload")}}
			require.NoError(t, producer.ExportData(ctx, records))
			assert.Equal(t, testcase.expected, records[0].Headers)
		})
	}
}

func TestClose_UnblocksInFlightExportData(t *testing.T) {
	fakeCluster, err := kfake.NewCluster(kfake.NumBrokers(1))
	require.NoError(t, err)

	clientCtx, clientCancel := context.WithCancel(t.Context())
	kgoClient, err := kgo.NewClient(
		kgo.SeedBrokers(fakeCluster.ListenAddrs()[0]),
		kgo.WithContext(clientCtx),
	)
	require.NoError(t, err)
	t.Cleanup(kgoClient.Close)

	// Shut down the broker so ExportData blocks indefinitely.
	fakeCluster.Close()

	producer := NewFranzSyncProducer(kgoClient, nil, nil, 1024*1024, clientCancel)

	records := []*kgo.Record{{Topic: "otlp_logs", Value: []byte("test")}}

	exportDone := make(chan error, 1)
	go func() { exportDone <- producer.ExportData(t.Context(), records) }()

	// Close must return and unblock ExportData within the deadline.
	closeCtx, closeCancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer closeCancel()

	err = producer.Close(closeCtx)
	if err != nil {
		require.ErrorIs(t, err, context.DeadlineExceeded, "Close returned unexpected error")
	}

	select {
	case <-exportDone: //nolint:errcheck
	case <-closeCtx.Done():
		t.Fatal("ExportData was not unblocked by Close; collector would hang on shutdown")
	}
}
