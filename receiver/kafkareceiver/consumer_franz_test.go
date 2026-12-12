// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package kafkareceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/kafkareceiver"

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kfake"
	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/kmsg"
	"github.com/twmb/franz-go/pkg/kversion"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componentstatus"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/config/configretry"
	"go.opentelemetry.io/collector/consumer/consumererror"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/collector/pdata/testdata"
	"go.opentelemetry.io/collector/receiver/receiverhelper"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/sdk/metric/metricdata/metricdatatest"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/kafka/kafkatest"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/kafka/configkafka"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/kafkareceiver/internal/metadata"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/kafkareceiver/internal/metadatatest"
)

func TestPartitionProcessing(t *testing.T) {
	t.Run("blocked partition", func(t *testing.T) {
		// A slow partition does not stop another partition.
		h := newPartitionProcessingHarness(t, 2, func(cfg *Config) {
			cfg.MessageMarking.After = true
		})
		// Hold partition 0 inside consume until the test ends.
		blocked := make(chan struct{})
		defer close(blocked)
		started := make(chan struct{}, 1)
		healthy := make(chan struct{}, 1)
		h.start(func(ctx context.Context, record *kgo.Record, _ attribute.Set, _ *partitionTelemetry) error {
			switch record.Partition {
			case 0:
				notify(started)
				select {
				case <-blocked:
					return nil
				case <-ctx.Done():
					return context.Cause(ctx)
				}
			case 1:
				notify(healthy)
			}
			return nil
		})

		// Pin partition 0 in consume before partition 1 receives work.
		h.produce(0, "blocked")
		waitSignal(t, started, "partition 0 did not start")
		metadatatest.AssertEqualKafkaReceiverPartitionInFlightRecords(t, h.telemetry, []metricdata.DataPoint[int64]{
			{Attributes: attribute.NewSet(attribute.String("topic", h.topic), attribute.Int("partition", 0)), Value: 1},
			{Attributes: attribute.NewSet(attribute.String("topic", h.topic), attribute.Int("partition", 1))},
		}, metricdatatest.IgnoreTimestamp())
		h.produce(1, "healthy")
		waitSignal(t, healthy, "partition 1 was blocked by partition 0")
	})

	t.Run("rebalance", func(t *testing.T) {
		// Every produced record is processed after forced rebalances.
		const recordCount = 10
		h := newPartitionProcessingHarness(t, 1, func(cfg *Config) {
			cfg.ConsumerConfig.GroupRebalanceStrategies = []configkafka.GroupRebalanceStrategy{
				configkafka.RangeBalanceStrategy,
			}
		})
		var (
			mu   sync.Mutex
			seen = make(map[int64]struct{}, recordCount)
		)
		h.start(func(_ context.Context, record *kgo.Record, _ attribute.Set, _ *partitionTelemetry) error {
			mu.Lock()
			seen[record.Offset] = struct{}{}
			mu.Unlock()
			return nil
		})
		records := make([]*kgo.Record, recordCount)
		for i := range records {
			records[i] = &kgo.Record{Partition: 0}
		}
		h.produceRecords(records...)
		// ForceRebalance may revoke and reassign the partition while records
		// are still in the mailbox or in the worker.
		for range 3 {
			h.consumer.client.ForceRebalance()
			runtime.Gosched()
		}
		require.Eventually(t, func() bool {
			mu.Lock()
			defer mu.Unlock()
			return len(seen) == recordCount
		}, 5*time.Second, 10*time.Millisecond)
	})

	t.Run("rewind control reports whether offset was applied", func(t *testing.T) {
		cases := []struct {
			name        string
			current     bool
			wantApplied bool
			wantPending bool
			wantPaused  bool
		}{
			{
				name:        "current partition",
				current:     true,
				wantApplied: true,
				wantPending: false,
				wantPaused:  false,
			},
			{
				name:        "stale partition",
				current:     false,
				wantApplied: false,
				wantPending: true,
				wantPaused:  true,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				client, _ := mustNewFakeCluster(t, kfake.SeedTopics(1, "test"))
				tp := topicPartition{topic: "test", partition: 0}
				partitionConsumer := &pc{
					ctx:     t.Context(),
					mailbox: newPartitionMailbox(t.Context(), 1, 0),
				}
				partitionConsumer.addPauseReason(partitionPauseRewind | partitionPauseBackpressure)
				partitionConsumer.mailbox.requestRewind(
					&kgo.Record{Topic: "test", Partition: 0, Offset: 1},
					true,
					func() {},
				)

				current := partitionConsumer
				if !tc.current {
					current = &pc{ctx: t.Context()}
				}
				consumer := franzConsumer{
					client:      client,
					assignments: map[topicPartition]*pc{tp: current},
					controls:    make(chan partitionControl, 1),
					closing:     make(chan struct{}),
				}

				applied := make(chan bool, 1)
				go func() {
					applied <- consumer.applyMailboxRewind(
						partitionConsumer,
						tp,
						map[string][]int32{"test": {0}},
					)
				}()

				control := <-consumer.controls
				consumer.opsMu.Lock()
				consumer.processControlLocked(control)
				consumer.opsMu.Unlock()

				require.Equal(t, tc.wantApplied, <-applied)
				require.Equal(t, tc.wantPending, partitionConsumer.mailbox.hasPendingOffsetChange())
				require.Equal(t, tc.wantPaused, partitionConsumer.pauseReasons.Load() != 0)
			})
		}
	})

	t.Run("ignores control after cancellation", func(t *testing.T) {
		// A cancelled partition does not apply a rewind.
		client, _ := mustNewFakeCluster(t, kfake.SeedTopics(1, "test"))
		ctx, cancel := context.WithCancel(t.Context())
		partitionConsumer := &pc{ctx: ctx, mailbox: newPartitionMailbox(ctx, 1, 0)}
		partitionConsumer.mailbox.requestRewind(&kgo.Record{Topic: "test", Partition: 0, Offset: 1}, true, func() {})
		// Cancel before the poll loop sees the control. SetOffsets must not run.
		cancel()
		tp := topicPartition{topic: "test", partition: 0}
		consumer := franzConsumer{
			client:      client,
			assignments: map[topicPartition]*pc{tp: partitionConsumer},
		}
		applied := make(chan bool, 1)
		consumer.opsMu.Lock()
		consumer.processControlLocked(partitionControl{tp: tp, pc: partitionConsumer, applied: applied})
		consumer.opsMu.Unlock()
		// The rewind is still pending, so processControlLocked did not take it.
		require.False(t, <-applied)
		require.NotNil(t, partitionConsumer.mailbox.takeOffsetChange())
	})

	t.Run("full mailbox", func(t *testing.T) {
		// A full mailbox pauses fetch. After drain, fetch resumes. Later
		// records are processed.
		h := newPartitionProcessingHarness(t, 1, func(cfg *Config) {
			// One record per fetch so the mailbox fills from later polls.
			cfg.ConsumerConfig.MaxFetchSize = 1
		})
		started := make(chan struct{}, 1)
		release := make(chan struct{})
		var processed atomic.Int64
		h.start(func(ctx context.Context, _ *kgo.Record, _ attribute.Set, _ *partitionTelemetry) error {
			notify(started)
			select {
			case <-release:
			case <-ctx.Done():
			}
			processed.Add(1)
			return nil
		})
		h.produce(0, "first")
		waitSignal(t, started, "first record did not start")
		// Capacity is 1. The first record occupies the worker, so the next
		// fetches fill the mailbox and pause the partition.
		h.produce(0, "second")
		h.produce(0, "third")
		h.waitPaused(1)
		close(release)
		waitAtomic(t, &processed, 3)
		h.waitPaused(0)
		h.produce(0, "after-resume")
		waitAtomic(t, &processed, 4)
	})

	t.Run("transient retry", func(t *testing.T) {
		// A transient error rewinds the partition until processing succeeds.
		h := newPartitionProcessingHarness(t, 1, func(cfg *Config) {
			cfg.MessageMarking = MessageMarking{After: true, OnError: false}
			cfg.ErrorBackOff = configretry.BackOffConfig{
				Enabled:             true,
				InitialInterval:     10 * time.Millisecond,
				MaxInterval:         20 * time.Millisecond,
				MaxElapsedTime:      50 * time.Millisecond,
				RandomizationFactor: 0,
				Multiplier:          1,
			}
		})
		var first atomic.Pointer[kgo.Record]
		var processed atomic.Int64
		h.start(func(_ context.Context, record *kgo.Record, _ attribute.Set, _ *partitionTelemetry) error {
			// Inner backoff retries the same *kgo.Record. A later PollRecords
			// fetch allocates a new record for the same offset. Franz-go does
			// not pool these pointers. If it did, waitAtomic would time out.
			if first.CompareAndSwap(nil, record) || first.Load() == record {
				return errors.New("transient failure")
			}
			processed.Add(1)
			return nil
		})
		h.produce(0, "retry")
		waitAtomic(t, &processed, 1)
	})

	t.Run("terminal error clears mailbox", func(t *testing.T) {
		// A permanent error discards queued batches and pauses fetch. Later
		// records are not processed.
		h := newPartitionProcessingHarness(t, 1, func(cfg *Config) {
			cfg.ConsumerConfig.MaxFetchSize = 1
			cfg.PartitionProcessing.MaxPrefetch.Batches = 3
			cfg.MessageMarking = MessageMarking{After: true, OnPermanentError: false}
		})
		started := make(chan struct{}, 1)
		release := make(chan struct{})
		var attempts atomic.Int64
		h.start(func(ctx context.Context, _ *kgo.Record, _ attribute.Set, _ *partitionTelemetry) error {
			attempts.Add(1)
			notify(started)
			select {
			case <-release:
			case <-ctx.Done():
				return context.Cause(ctx)
			}
			return consumererror.NewPermanent(errors.New("permanent failure"))
		})
		pc := h.assignment(0)
		h.produce(0, "first")
		waitSignal(t, started, "first record did not start")
		// Queue more batches while the first record is still in consume.
		h.produce(0, "second")
		h.produce(0, "third")
		require.Eventually(t, func() bool {
			return queued(t, pc.mailbox) > 0
		}, 5*time.Second, 10*time.Millisecond)
		// The worker returns a permanent error, discards the queued batches,
		// cancels the partition, and leaves fetch paused.
		close(release)
		h.waitPaused(1)
		require.Eventually(t, func() bool {
			return queued(t, pc.mailbox) == 0
		}, 5*time.Second, 10*time.Millisecond)
		require.Eventually(t, func() bool {
			return pc.ctx.Err() != nil
		}, 5*time.Second, 10*time.Millisecond)
		h.produce(0, "still paused")
		require.Never(t, func() bool {
			return attempts.Load() > 1
		}, 500*time.Millisecond, 10*time.Millisecond)
	})
}

type partitionProcessingHarness struct {
	t          *testing.T
	topic      string
	producer   *kgo.Client
	cfg        *Config
	consumer   *franzConsumer
	telemetry  *componenttest.Telemetry
	partitions int
}

type gaugeSample struct {
	Partition int64
	Value     int64
}

// assignmentLockObserver checks whether the assignment write lock is available
// when the metrics callback records an observation.
type assignmentLockObserver struct {
	metric.Int64Observer
	mu       *sync.RWMutex
	acquired bool
}

// Observe records whether partition lifecycle code could acquire the assignment
// write lock at this point in the metrics callback.
func (o *assignmentLockObserver) Observe(int64, ...metric.ObserveOption) {
	o.acquired = o.mu.TryLock()
	if o.acquired {
		o.mu.Unlock()
	}
}

// TestObserveGaugeDoesNotBlockAssignmentLifecycle verifies that recording
// async gauges does not hold the lock needed by partition lifecycle hooks.
func TestObserveGaugeDoesNotBlockAssignmentLifecycle(t *testing.T) {
	cases := []struct {
		name    string
		observe func(*franzConsumer, context.Context, metric.Int64Observer) error
	}{
		{
			name:    "offset lag",
			observe: (*franzConsumer).observeOffsetLag,
		},
		{
			name:    "current offset",
			observe: (*franzConsumer).observeCurrentOffset,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Publish one assignment with observable values.
			partitionConsumer := &pc{ctx: t.Context()}
			partitionConsumer.offsetLagReportable.Store(true)
			partitionConsumer.currentOffsetReportable.Store(true)
			consumer := &franzConsumer{
				assignments: map[topicPartition]*pc{
					{topic: "test", partition: 0}: partitionConsumer,
				},
			}
			consumer.mu.Lock()
			consumer.storeAssignmentSnapshot()
			consumer.mu.Unlock()

			observer := &assignmentLockObserver{
				mu: &consumer.mu, // Use the consumer lock so we can confirm it is not held
			}

			// Simulate a metric collection cycle
			require.NoError(t, tc.observe(consumer, t.Context(), observer))

			// Verify the lock was never acquired
			require.True(t, observer.acquired, "gauge observation held the assignment lock")
		})
	}
}

// countingObserver counts gauge observations delivered by a metrics callback.
type countingObserver struct {
	metric.Int64Observer
	count int
}

func (o *countingObserver) Observe(int64, ...metric.ObserveOption) {
	o.count++
}

// TestObserveGaugeSkipsUnreportablePartitions verifies both async gauge
// callbacks skip partitions without a reportable value and that lost
// assignments are excluded from the snapshot.
func TestObserveGaugeSkipsUnreportablePartitions(t *testing.T) {
	observers := []struct {
		name    string
		observe func(*franzConsumer, context.Context, metric.Int64Observer) error
	}{
		{name: "offset lag", observe: (*franzConsumer).observeOffsetLag},
		{name: "current offset", observe: (*franzConsumer).observeCurrentOffset},
	}
	cases := []struct {
		name     string
		setup    func(*pc)
		expected int
	}{
		{
			// Covers freshly assigned and terminally paused partitions alike:
			// both leave the reportable flags unset.
			name:     "not reportable",
			setup:    func(*pc) {},
			expected: 0,
		},
		{
			name: "partition lost",
			setup: func(p *pc) {
				p.offsetLagReportable.Store(true)
				p.currentOffsetReportable.Store(true)
				p.cancel(errors.New("partition lost"))
			},
			expected: 0,
		},
		{
			name: "reportable",
			setup: func(p *pc) {
				p.offsetLagReportable.Store(true)
				p.currentOffsetReportable.Store(true)
			},
			expected: 1,
		},
	}

	for _, obs := range observers {
		for _, tc := range cases {
			t.Run(obs.name+"/"+tc.name, func(t *testing.T) {
				partitionConsumer := &pc{}
				partitionConsumer.ctx, partitionConsumer.cancel = context.WithCancelCause(t.Context())
				tc.setup(partitionConsumer)
				consumer := &franzConsumer{
					assignments: map[topicPartition]*pc{
						{topic: "test", partition: 0}: partitionConsumer,
					},
				}
				consumer.mu.Lock()
				consumer.storeAssignmentSnapshot()
				consumer.mu.Unlock()

				observer := &countingObserver{}
				require.NoError(t, obs.observe(consumer, t.Context(), observer))
				require.Equal(t, tc.expected, observer.count)
			})
		}
	}
}

// TestObserveGaugeNilSnapshot verifies callbacks are a no-op before any assignment.
func TestObserveGaugeNilSnapshot(t *testing.T) {
	consumer := &franzConsumer{}
	observer := &countingObserver{}
	require.NoError(t, consumer.observeOffsetLag(t.Context(), observer))
	require.NoError(t, consumer.observeCurrentOffset(t.Context(), observer))
	require.Equal(t, 0, observer.count)
}

func readGaugeSamples(t *testing.T, telemetry *componenttest.Telemetry, metricName string) []gaugeSample {
	t.Helper()
	metric, err := telemetry.GetMetric(metricName)
	if err != nil {
		return nil
	}
	gauge, ok := metric.Data.(metricdata.Gauge[int64])
	require.True(t, ok, "%s metric must be an int64 gauge", metricName)

	samples := make([]gaugeSample, 0, len(gauge.DataPoints))
	for _, dp := range gauge.DataPoints {
		partition, ok := dp.Attributes.Value("partition")
		require.True(t, ok, "%s datapoint must have partition", metricName)
		samples = append(samples, gaugeSample{
			Partition: partition.AsInt64(),
			Value:     dp.Value,
		})
	}
	return samples
}

func requireGaugeSamples(t *testing.T, telemetry *componenttest.Telemetry, metricName, stage string, expected ...gaugeSample) {
	t.Helper()
	require.EventuallyWithT(t, func(ct *assert.CollectT) {
		actual := readGaugeSamples(t, telemetry, metricName)
		assert.Len(ct, actual, len(expected), "unexpected %s samples %s: %+v", metricName, stage, actual)
		assert.ElementsMatch(ct, expected, actual, "unexpected %s samples %s", metricName, stage)
	}, 5*time.Second, 10*time.Millisecond)
}

func newPartitionProcessingHarness(t *testing.T, partitions int, configure func(*Config)) *partitionProcessingHarness {
	t.Helper()

	const topic = "otlp_spans"
	cluster, clientConfig := kafkatest.NewCluster(t, kfake.SeedTopics(int32(partitions), topic))
	kafkaClient := mustNewClient(t, cluster)
	t.Cleanup(func() { deleteConsumerGroups(t, kafkaClient) })
	cfg := createDefaultConfig().(*Config)
	cfg.ClientConfig = clientConfig
	cfg.ConsumerConfig.InitialOffset = "earliest"
	cfg.ConsumerConfig.MaxFetchWait = 10 * time.Millisecond
	cfg.ConsumerConfig.GroupID = t.Name()
	// These tests cover independent workers only.
	cfg.PartitionProcessing = PartitionProcessing{
		Independent: true,
		MaxPrefetch: MaxPrefetchConfig{Batches: 1},
		MaxInFlight: MaxInFlightConfig{Records: 1},
	}
	if configure != nil {
		configure(cfg)
	}

	producer, err := kgo.NewClient(
		kgo.SeedBrokers(cfg.ClientConfig.Brokers...),
		kgo.RecordPartitioner(kgo.ManualPartitioner()),
	)
	require.NoError(t, err)
	t.Cleanup(producer.Close)

	return &partitionProcessingHarness{
		t:          t,
		topic:      topic,
		producer:   producer,
		cfg:        cfg,
		partitions: partitions,
	}
}

func (h *partitionProcessingHarness) start(consume func(context.Context, *kgo.Record, attribute.Set, *partitionTelemetry) error) {
	h.t.Helper()

	settings, telemetry, _ := mustNewSettings(h.t)
	consumeFn := func(component.Host, *receiverhelper.ObsReport, *metadata.TelemetryBuilder) (consumeMessageFunc, error) {
		return consumeMessageFunc(consume), nil
	}
	consumer, err := newFranzKafkaConsumer(h.cfg, settings, []string{h.topic}, nil, consumeFn)
	require.NoError(h.t, err)
	require.NoError(h.t, consumer.Start(h.t.Context(), componenttest.NewNopHost()))
	h.consumer = consumer
	h.telemetry = telemetry
	h.t.Cleanup(func() {
		// Cleanup runs after t.Context() is canceled. Shutdown needs a live context.
		require.NoError(h.t, h.consumer.Shutdown(context.Background()))
	})
	h.waitAssignments(h.partitions)
}

func (h *partitionProcessingHarness) produce(partition int32, value string) {
	h.t.Helper()
	h.produceRecords(&kgo.Record{
		Topic:     h.topic,
		Partition: partition,
		Value:     []byte(value),
	})
}

func (h *partitionProcessingHarness) produceRecords(records ...*kgo.Record) {
	h.t.Helper()
	for _, record := range records {
		if record.Topic == "" {
			record.Topic = h.topic
		}
	}
	require.NoError(h.t, h.producer.ProduceSync(h.t.Context(), records...).FirstErr())
}

func (h *partitionProcessingHarness) waitAssignments(want int) {
	h.t.Helper()
	require.Eventually(h.t, func() bool {
		h.consumer.mu.RLock()
		defer h.consumer.mu.RUnlock()
		return len(h.consumer.assignments) == want
	}, 5*time.Second, 10*time.Millisecond)
}

func (h *partitionProcessingHarness) waitPaused(want int) {
	h.t.Helper()
	require.Eventually(h.t, func() bool {
		// PauseFetchPartitions(nil) returns the current paused set without pausing more.
		paused := h.consumer.client.PauseFetchPartitions(nil)
		return len(paused[h.topic]) == want
	}, 5*time.Second, 10*time.Millisecond)
}

func (h *partitionProcessingHarness) assignment(partition int32) *pc {
	h.t.Helper()
	tp := topicPartition{topic: h.topic, partition: partition}
	h.consumer.mu.RLock()
	defer h.consumer.mu.RUnlock()
	partitionConsumer := h.consumer.assignments[tp]
	require.NotNil(h.t, partitionConsumer)
	return partitionConsumer
}

func (h *partitionProcessingHarness) waitAssignmentChanged(partition int32, previous *pc) *pc {
	h.t.Helper()
	tp := topicPartition{topic: h.topic, partition: partition}
	var current *pc
	require.Eventually(h.t, func() bool {
		h.consumer.mu.RLock()
		defer h.consumer.mu.RUnlock()
		current = h.consumer.assignments[tp]
		return current != nil && current != previous
	}, 5*time.Second, 10*time.Millisecond)
	return current
}

func (h *partitionProcessingHarness) hasOffsetLag() bool {
	h.t.Helper()
	got, err := h.telemetry.GetMetric("otelcol_kafka_receiver_offset_lag")
	if err != nil {
		return false
	}
	gauge, ok := got.Data.(metricdata.Gauge[int64])
	return ok && len(gauge.DataPoints) > 0
}

func (h *partitionProcessingHarness) waitOffsetLag() {
	h.t.Helper()
	require.Eventually(h.t, h.hasOffsetLag, 5*time.Second, 10*time.Millisecond)
}

func waitSignal(t *testing.T, ch <-chan struct{}, msg string) {
	t.Helper()
	require.Eventually(t, func() bool {
		select {
		case <-ch:
			return true
		default:
			return false
		}
	}, 5*time.Second, 10*time.Millisecond, msg)
}

func newStaleWorkerConsumer(t *testing.T, kafkaClient *kgo.Client, cfg *Config, topic string) *franzConsumer {
	t.Helper()
	cfg.PartitionProcessing = PartitionProcessing{
		Independent: true,
		MaxPrefetch: MaxPrefetchConfig{Batches: 2},
		MaxInFlight: MaxInFlightConfig{Records: 1},
	}
	cfg.ConsumerConfig.SessionTimeout = 20 * time.Millisecond
	cfg.MessageMarking.After = true
	settings, _, _ := mustNewSettings(t)
	consumer, err := newFranzKafkaConsumer(cfg, settings, []string{topic}, nil, nil)
	require.NoError(t, err)
	consumer.client = kafkaClient
	return consumer
}

func runStaleWorkerReplacement(
	t *testing.T,
	consumer *franzConsumer,
	client *kgo.Client,
	topic string,
	batch kgo.FetchTopicPartition,
	consumeErr error,
	onEnqueue func(*pc, partitionPauseReason),
	afterReplacement func(),
) {
	t.Helper()
	processingStarted := make(chan struct{})
	releaseProcessing := make(chan struct{})
	consumer.consumeMessage = func(context.Context, *kgo.Record, attribute.Set, *partitionTelemetry) error {
		close(processingStarted)
		<-releaseProcessing
		return consumeErr
	}

	assignmentCtx, cancelAssignment := context.WithCancel(t.Context())
	defer cancelAssignment()
	partitions := map[string][]int32{topic: {0}}
	consumer.assigned(assignmentCtx, client, partitions)
	stale := consumer.assignments[topicPartition{topic: topic, partition: 0}]
	if onEnqueue == nil {
		onEnqueue = func(*pc, partitionPauseReason) {}
	}
	require.True(t, stale.mailbox.enqueue(batch, func(reason partitionPauseReason) {
		onEnqueue(stale, reason)
	}))
	waitSignal(t, processingStarted, "stale worker did not start processing")

	consumer.lost(t.Context(), nil, partitions, true)
	consumer.assigned(assignmentCtx, client, partitions)
	require.NotSame(t, stale, consumer.assignments[topicPartition{topic: topic, partition: 0}])
	if afterReplacement != nil {
		afterReplacement()
	}

	staleDone := make(chan struct{})
	go func() {
		stale.wg.Wait()
		close(staleDone)
	}()
	close(releaseProcessing)
	waitSignal(t, staleDone, "stale worker did not stop")
}

func waitAtomic(t *testing.T, got *atomic.Int64, want int64) {
	t.Helper()
	require.Eventually(t, func() bool {
		return got.Load() == want
	}, 5*time.Second, 10*time.Millisecond)
}

func notify(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

func TestConsumerShutdownConsuming(t *testing.T) {
	type tCfg struct {
		mark        MessageMarking
		backOff     configretry.BackOffConfig
		returnError bool
	}
	type assertions struct {
		firstBatchProcessedCount  int64
		secondBatchProcessedCount int64
		committedOffset           int64
	}
	type testCase struct {
		name       string
		testConfig tCfg
		want       assertions
	}
	testCases := []testCase{
		{
			name:       "BackOff default marking",
			testConfig: tCfg{MessageMarking{}, configretry.NewDefaultBackOffConfig(), false},
			want: assertions{
				firstBatchProcessedCount:  1,
				secondBatchProcessedCount: 2,
				committedOffset:           2,
			},
		},
		{
			name:       "NoBackoff default marking",
			testConfig: tCfg{MessageMarking{}, configretry.BackOffConfig{Enabled: false}, false},
			want: assertions{
				firstBatchProcessedCount:  1,
				secondBatchProcessedCount: 2,
				committedOffset:           2,
			},
		},
		{
			name:       "BackOff default marking with error",
			testConfig: tCfg{MessageMarking{}, configretry.NewDefaultBackOffConfig(), true},
			want: assertions{
				firstBatchProcessedCount:  1,
				secondBatchProcessedCount: 2,
				committedOffset:           2,
			},
		},
		{
			name:       "NoBackoff default marking with error",
			testConfig: tCfg{MessageMarking{}, configretry.BackOffConfig{Enabled: false}, true},
			want: assertions{
				firstBatchProcessedCount:  1,
				secondBatchProcessedCount: 2,
				committedOffset:           2,
			},
		},
		{
			name:       "BackOff after marking",
			testConfig: tCfg{MessageMarking{After: true}, configretry.NewDefaultBackOffConfig(), false},
			want: assertions{
				firstBatchProcessedCount:  1,
				secondBatchProcessedCount: 2,
				committedOffset:           2,
			},
		},
		{
			name:       "NoBackoff after marking",
			testConfig: tCfg{MessageMarking{After: true}, configretry.BackOffConfig{Enabled: false}, false},
			want: assertions{
				firstBatchProcessedCount:  1,
				secondBatchProcessedCount: 2,
				committedOffset:           2,
			},
		},
		// With error
		{
			name:       "BackOff after marking with error",
			testConfig: tCfg{MessageMarking{After: true}, configretry.NewDefaultBackOffConfig(), true},
			want: assertions{
				firstBatchProcessedCount:  1,
				secondBatchProcessedCount: 2,
				committedOffset:           0,
			},
		},
		{
			name:       "NoBackoff after marking with error",
			testConfig: tCfg{MessageMarking{After: true}, configretry.BackOffConfig{Enabled: false}, true},
			want: assertions{
				firstBatchProcessedCount:  1,
				secondBatchProcessedCount: 2,
				committedOffset:           0,
			},
		},
		// WithError OnError=true
		{
			name:       "BackOff after marking with error and OnError=true",
			testConfig: tCfg{MessageMarking{After: true, OnError: true}, configretry.NewDefaultBackOffConfig(), true},
			want: assertions{
				firstBatchProcessedCount:  1,
				secondBatchProcessedCount: 2,
				committedOffset:           0,
			},
		},
		{
			name:       "NoBackoff after marking with error and OnError=true",
			testConfig: tCfg{MessageMarking{After: true, OnError: true}, configretry.BackOffConfig{Enabled: false}, true},
			want: assertions{
				firstBatchProcessedCount:  1,
				secondBatchProcessedCount: 2,
				committedOffset:           0,
			},
		},
	}

	// Create some traces for sending to the otlp_spans topic.
	const topic = "otlp_spans"
	traces := testdata.GenerateTraces(5)
	data, err := (&ptrace.ProtoMarshaler{}).MarshalTraces(traces)
	require.NoError(t, err)
	rs := []*kgo.Record{
		{Topic: topic, Value: data},
		{Topic: topic, Value: data},
	}

	testShutdown := func(tb testing.TB, testConfig tCfg, want assertions) {
		// Test that the consumer shuts down while consuming a message and
		// commits the offset after it's left the group.

		kafkaClient, cfg := mustNewFakeCluster(tb, kfake.SeedTopics(1, topic))
		cfg.ConsumerConfig.GroupID = tb.Name()
		cfg.ConsumerConfig.AutoCommit = configkafka.AutoCommitConfig{Enable: true, Interval: 10 * time.Second}
		// Set MinFetchSize to ensure all records are fetched at once
		cfg.ConsumerConfig.MinFetchSize = int32(len(data) * len(rs))
		// Use a very short MaxFetchWait to avoid delays when MinFetchSize cannot be met
		cfg.ConsumerConfig.MaxFetchWait = 10 * time.Millisecond
		cfg.ErrorBackOff = testConfig.backOff
		cfg.MessageMarking = testConfig.mark

		var called atomic.Int64
		var wg sync.WaitGroup
		settings, _, _ := mustNewSettings(tb)
		newConsumeFunc := func() (newConsumeMessageFunc, chan<- struct{}) {
			consuming := make(chan struct{})
			return func(component.Host, *receiverhelper.ObsReport, *metadata.TelemetryBuilder) (consumeMessageFunc, error) {
				return func(ctx context.Context, _ *kgo.Record, _ attribute.Set, _ *partitionTelemetry) error {
					wg.Add(1)
					defer wg.Done()

					<-consuming
					called.Add(1)
					// Wait for the consumer to shutdown.
					<-ctx.Done()
					if testConfig.returnError {
						return errors.New("error")
					}
					return nil
				}, nil
			}, consuming
		}

		test := func(tb testing.TB, expected int64) {
			ctx := t.Context()
			consumeFn, consuming := newConsumeFunc()
			consumer, e := newFranzKafkaConsumer(cfg, settings, []string{topic}, nil, consumeFn)
			require.NoError(tb, e)
			require.NoError(tb, consumer.Start(ctx, componenttest.NewNopHost()))
			require.NoError(tb, kafkaClient.ProduceSync(ctx, rs...).FirstErr())

			// Use longer timeout on Windows due to tick granularity and slower CI
			timeout := 2 * time.Second
			if runtime.GOOS == "windows" {
				timeout = 5 * time.Second
			}

			select {
			case consuming <- struct{}{}:
				close(consuming) // Close the channel so the rest exit.
			case <-time.After(timeout):
				tb.Fatal("expected to consume a message")
			}

			require.NoError(tb, consumer.Shutdown(ctx))
			wg.Wait() // Wait for the consume functions to exit.
			// Ensure that the consume function was called twice.
			assert.Equal(tb, expected, called.Load(), "consume function processed calls mismatch")
		}

		test(tb, want.firstBatchProcessedCount)
		test(tb, want.secondBatchProcessedCount)

		offsets, err := kadm.NewClient(kafkaClient).FetchOffsets(t.Context(), tb.Name())
		require.NoError(tb, err)
		// Lookup the last committed offset for partition 0
		offset, _ := offsets.Lookup(topic, 0)
		assert.Equal(tb, want.committedOffset, offset.At)
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			testShutdown(t, tc.testConfig, tc.want)
		})
	}
}

func TestConsumerShutdownNotStarted(t *testing.T) {
	_, cfg := mustNewFakeCluster(t, kfake.SeedTopics(1, "test"))
	settings, _, _ := mustNewSettings(t)
	consumeFn := func(component.Host, *receiverhelper.ObsReport, *metadata.TelemetryBuilder) (consumeMessageFunc, error) {
		return func(_ context.Context, _ *kgo.Record, _ attribute.Set, _ *partitionTelemetry) error {
			return nil
		}, nil
	}
	c, err := newFranzKafkaConsumer(cfg, settings, []string{"test"}, nil, consumeFn)
	require.NoError(t, err)

	for range 2 {
		require.NoError(t, c.Shutdown(t.Context()))
	}

	// Verify internal signal that there's nothing to shut down.
	// (Same package, so we can call the unexported helper.)
	require.False(t, c.triggerShutdown(), "triggerShutdown should indicate no-op when never started")
}

// TestRaceLostVsConsume verifies no data race occurs between concurrent
// message processing (which calls pc.add / pc.done) and partition revocation
// handling (lost() → pc.wait). It spins up a kfake cluster, floods them with
// records, and repeatedly invokes lost() while consumption is in-flight.
func TestRaceLostVsConsume(t *testing.T) {
	topic := "otlp_spans"
	kafkaClient, cfg := mustNewFakeCluster(t, kfake.SeedTopics(1, topic))
	cfg.ConsumerConfig.GroupID = t.Name()
	cfg.ConsumerConfig.MaxFetchSize = 1 // Force a lot of iterations of consume()
	cfg.ConsumerConfig.AutoCommit = configkafka.AutoCommitConfig{
		Enable: true, Interval: 100 * time.Millisecond,
	}

	// Produce records.
	var rs []*kgo.Record
	for range 500 {
		traces := testdata.GenerateTraces(5)
		data, err := (&ptrace.ProtoMarshaler{}).MarshalTraces(traces)
		require.NoError(t, err)
		rs = append(rs, &kgo.Record{Topic: topic, Value: data})
	}
	require.NoError(t, kafkaClient.ProduceSync(t.Context(), rs...).FirstErr())
	settings, _, _ := mustNewSettings(t)

	// Noop consume function.
	consumeFn := func(component.Host, *receiverhelper.ObsReport, *metadata.TelemetryBuilder) (consumeMessageFunc, error) {
		return func(context.Context, *kgo.Record, attribute.Set, *partitionTelemetry) error {
			return nil
		}, nil
	}

	c, err := newFranzKafkaConsumer(cfg, settings, []string{topic}, nil, consumeFn)
	require.NoError(t, err)
	require.NoError(t, c.Start(t.Context(), componenttest.NewNopHost()))

	done := make(chan struct{})
	// Hammer lost/assigned and rebalance in a goroutine.
	go func() {
		defer close(done)
		topicMap := map[string][]int32{topic: {0}}
		for range 2000 {
			c.lost(t.Context(), nil, topicMap, false)
			c.assigned(t.Context(), kafkaClient, topicMap)
			c.client.ForceRebalance()
		}
	}()

	<-done
	require.NoError(t, c.Shutdown(t.Context()))
}

func TestLost(t *testing.T) {
	// It is possible that lost is called multiple times for the same partition
	// or called with a topic/partition that hasn't been assigned. This test
	// ensures that `lost` works without error in both cases.
	_, cfg := mustNewFakeCluster(t, kfake.SeedTopics(1, "test"))
	settings, _, _ := mustNewSettings(t)

	consumeFn := func(component.Host, *receiverhelper.ObsReport, *metadata.TelemetryBuilder) (consumeMessageFunc, error) {
		return func(_ context.Context, _ *kgo.Record, _ attribute.Set, _ *partitionTelemetry) error {
			return nil
		}, nil
	}
	c, err := newFranzKafkaConsumer(cfg, settings, []string{"test"}, nil, consumeFn)
	require.NoError(t, err)
	require.NoError(t, c.Start(t.Context(), componenttest.NewNopHost()))
	defer func() { require.NoError(t, c.Shutdown(t.Context())) }()

	// Call lost couple of times for same partition
	lostM := map[string][]int32{"test": {0}}
	c.lost(t.Context(), nil, lostM, false)
	c.lost(t.Context(), nil, lostM, false)

	// Call lost for a topic and partition that was not assigned
	c.lost(t.Context(), nil, map[string][]int32{"404": {0}}, true)
}

func TestLostFatalWait(t *testing.T) {
	cases := []struct {
		name           string
		independent    bool
		sessionTimeout time.Duration
		wantWait       bool
	}{
		{
			name: "legacy returns immediately",
		},
		{
			name:        "independent waits for worker",
			independent: true,
			wantWait:    true,
		},
		{
			name:           "independent wait is bounded",
			independent:    true,
			sessionTimeout: 20 * time.Millisecond,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, cfg := mustNewFakeCluster(t, kfake.SeedTopics(1, "test"))
			cfg.PartitionProcessing.Independent = tc.independent
			if tc.sessionTimeout > 0 {
				cfg.ConsumerConfig.SessionTimeout = tc.sessionTimeout
			}
			settings, _, _ := mustNewSettings(t)
			c, err := newFranzKafkaConsumer(cfg, settings, []string{"test"}, nil, nil)
			require.NoError(t, err)

			ctx, cancel := context.WithCancelCause(t.Context())
			partitionConsumer := &pc{
				ctx:    ctx,
				cancel: cancel,
			}
			partitionConsumer.wg.Add(1)
			c.assignments[topicPartition{topic: "test", partition: 0}] = partitionConsumer

			done := make(chan struct{})
			go func() {
				defer close(done)
				c.lost(t.Context(), nil, map[string][]int32{"test": {0}}, true)
			}()
			t.Cleanup(func() {
				partitionConsumer.wg.Done()
				<-done
			})
			// lost() cancels the partition before it waits or returns.
			require.Eventually(t, func() bool {
				return partitionConsumer.ctx.Err() != nil
			}, 5*time.Second, 10*time.Millisecond)

			if tc.wantWait {
				require.Never(t, func() bool {
					select {
					case <-done:
						return true
					default:
						return false
					}
				}, 200*time.Millisecond, 10*time.Millisecond)
			} else {
				select {
				case <-done:
				case <-time.After(200 * time.Millisecond):
					t.Fatal("fatal partition loss exceeded its wait bound")
				}
			}
		})
	}
}

func TestStaleWorkerDoesNotMutateReplacement(t *testing.T) {
	// A worker that ignores cancellation can still run after fatal-loss timeout.
	// A replacement then owns the same topic-partition. The stale worker must
	// not pause fetch or mark commits for that partition.
	const topic = "test"

	t.Run("pause", func(t *testing.T) {
		kafkaClient, cfg := mustNewFakeCluster(t, kfake.SeedTopics(1, topic))
		cfg.MessageMarking.OnPermanentError = false
		consumer := newStaleWorkerConsumer(t, kafkaClient, cfg, topic)
		batch := mailboxBatch(0)
		batch.Topic = topic
		partitions := map[string][]int32{topic: {0}}
		runStaleWorkerReplacement(
			t,
			consumer,
			kafkaClient,
			topic,
			batch,
			consumererror.NewPermanent(errors.New("permanent failure")),
			func(stale *pc, reason partitionPauseReason) {
				stale.addPauseReason(reason)
				kafkaClient.PauseFetchPartitions(partitions)
			},
			func() {
				require.Empty(t, kafkaClient.PauseFetchPartitions(nil)[topic])
			},
		)
		require.Empty(t, kafkaClient.PauseFetchPartitions(nil)[topic])
	})

	t.Run("mark", func(t *testing.T) {
		kafkaClient, cfg := mustNewMarkedFakeCluster(t, kfake.SeedTopics(1, topic))
		consumer := newStaleWorkerConsumer(t, kafkaClient, cfg, topic)
		// Without this, franz-go drops the mark and the test passes even
		// when the stale worker is allowed to mark.
		consumePartition(t, kafkaClient, topic)
		batch := mailboxBatch(10)
		batch.Topic = topic
		batch.Records[0].Topic = topic
		batch.Records[0].Partition = 0
		runStaleWorkerReplacement(t, consumer, kafkaClient, topic, batch, nil, nil, func() {
			require.Empty(t, kafkaClient.MarkedOffsets()[topic])
		})
		require.Empty(t, kafkaClient.MarkedOffsets()[topic])
	})
}

func TestLostDiscardsQueuedBatches(t *testing.T) {
	// Fatal loss may return while a worker is still inside consumeMessage.
	// Queued batches must be dropped at cancel time, not when that worker exits.
	const topic = "test"
	kafkaClient, cfg := mustNewFakeCluster(t, kfake.SeedTopics(1, topic))
	cfg.PartitionProcessing = PartitionProcessing{
		Independent: true,
		MaxPrefetch: MaxPrefetchConfig{Batches: 2},
		MaxInFlight: MaxInFlightConfig{Records: 1},
	}
	cfg.ConsumerConfig.SessionTimeout = 20 * time.Millisecond

	settings, _, _ := mustNewSettings(t)
	consumer, err := newFranzKafkaConsumer(cfg, settings, []string{topic}, nil, nil)
	require.NoError(t, err)
	consumer.client = kafkaClient

	processingStarted := make(chan struct{})
	releaseProcessing := make(chan struct{})
	consumer.consumeMessage = func(context.Context, *kgo.Record, attribute.Set, *partitionTelemetry) error {
		close(processingStarted)
		<-releaseProcessing
		return nil
	}

	assignmentCtx, cancelAssignment := context.WithCancel(t.Context())
	defer cancelAssignment()
	partitions := map[string][]int32{topic: {0}}
	consumer.assigned(assignmentCtx, kafkaClient, partitions)
	pc := consumer.assignments[topicPartition{topic: topic, partition: 0}]

	inFlight := mailboxBatch(0)
	inFlight.Topic = topic
	require.True(t, pc.mailbox.enqueue(inFlight, func(partitionPauseReason) {}))
	waitSignal(t, processingStarted, "worker did not start processing")

	queued := mailboxBatch(1)
	queued.Topic = topic
	require.True(t, pc.mailbox.enqueue(queued, func(partitionPauseReason) {}))

	consumer.lost(t.Context(), nil, partitions, true)

	_, ok := pc.mailbox.dequeue(func() {})
	require.False(t, ok)

	close(releaseProcessing)
	staleDone := make(chan struct{})
	go func() {
		pc.wg.Wait()
		close(staleDone)
	}()
	waitSignal(t, staleDone, "worker did not stop")
}

// TestLostLeavesRestOfBatchToNextOwner runs the revoke callback in independent
// mode. lost() cancels the partition context while a batch is in flight, waits
// for the worker, then commits the marked offsets. Only processed records may be
// committed, the rest of the batch belongs to the next owner.
func TestLostLeavesRestOfBatchToNextOwner(t *testing.T) {
	const topic = "otlp_spans"
	const records = 20

	traces := testdata.GenerateTraces(1)
	data, err := (&ptrace.ProtoMarshaler{}).MarshalTraces(traces)
	require.NoError(t, err)

	kafkaClient, cfg := mustNewFakeCluster(t, kfake.SeedTopics(1, topic))
	cfg.ConsumerConfig.GroupID = t.Name()
	cfg.PartitionProcessing.Independent = true
	cfg.ConsumerConfig.AutoCommit = configkafka.AutoCommitConfig{
		Enable: true, Interval: time.Hour,
	}
	// Hold the fetch until every record is available.
	cfg.ConsumerConfig.MinFetchSize = int32(len(data) * records)

	var consumed atomic.Int64
	consuming := make(chan struct{}, 1)
	settings, _, logs := mustNewSettings(t)
	consumeFn := func(component.Host, *receiverhelper.ObsReport, *metadata.TelemetryBuilder) (consumeMessageFunc, error) {
		return func(ctx context.Context, _ *kgo.Record, _ attribute.Set, _ *partitionTelemetry) error {
			if consumed.Add(1) == 1 {
				notify(consuming)
				// Block until the revocation cancels us, like an exporter
				// waiting on a slow downstream.
				<-ctx.Done()
			}
			return ctx.Err()
		}, nil
	}

	c, err := newFranzKafkaConsumer(cfg, settings, []string{topic}, nil, consumeFn)
	require.NoError(t, err)
	require.NoError(t, c.Start(t.Context(), componenttest.NewNopHost()))
	defer func() { require.NoError(t, c.Shutdown(t.Context())) }()

	rs := make([]*kgo.Record, 0, records)
	for range records {
		rs = append(rs, &kgo.Record{Topic: topic, Value: data})
	}
	// One ProduceSync, so every record lands in a single record batch. That is
	// what keeps the fetch whole: a broker returns whole record batches, so it
	// cannot hand out part of one. Producing in several calls splits the fetch.
	require.NoError(t, kafkaClient.ProduceSync(t.Context(), rs...).FirstErr())

	waitSignal(t, consuming, "first record was not consumed")

	// The worker must hold the whole batch, as one batch. If the fetch split it
	// instead, lost() would discard the remainder from the mailbox and the
	// revoke would have nothing left to stop.
	require.Equal(t, []int64{records}, queuedRecords(logs),
		"the whole batch must be fetched at once and in flight when the partition is revoked")

	// The callback franz-go calls on a revocation. It cancels the partition
	// context, waits for the worker, and commits.
	c.lost(t.Context(), nil, map[string][]int32{topic: {0}}, false)

	assert.Equal(t, int64(1), consumed.Load(),
		"the batch loop must stop at the revocation")

	offsets, err := kadm.NewClient(kafkaClient).FetchOffsets(t.Context(), t.Name())
	require.NoError(t, err)
	offset, _ := offsets.Lookup(topic, 0)
	assert.Equal(t, int64(1), offset.At,
		"committing past the in-flight record drops the rest of the batch")
}

// queuedRecords reports the record count of every batch the poll loop handed to
// the partition worker, from the debug line dispatchPartitionBatches logs per
// batch. The counts stay per batch instead of being summed, so a fetch that was
// split tells apart from a single batch holding the same records.
func queuedRecords(logs *observer.ObservedLogs) []int64 {
	entries := logs.FilterMessage("queued fetched records").All()
	counts := make([]int64, 0, len(entries))
	for i := range entries {
		if count, ok := entries[i].ContextMap()["count"].(int64); ok {
			counts = append(counts, count)
		}
	}
	return counts
}

// TestHandleMessageRecordsDropped counts a record only when message marking
// commits past a record the pipeline did not accept.
func TestHandleMessageRecordsDropped(t *testing.T) {
	attrs := attribute.NewSet(
		attribute.String("topic", "test"),
		attribute.Int64("partition", 0),
	)
	permanent := consumererror.NewPermanent(errors.New("refused"))
	transient := errors.New("unavailable")
	mixed := consumererror.NewDownstream(errors.Join(permanent, transient))

	cases := []struct {
		name      string
		marking   MessageMarking
		err       error
		cancelled bool
		dropped   int64
	}{
		{name: "default skips a failed record", err: transient, dropped: 1},
		{name: "mark after keeps a failed record", marking: MessageMarking{After: true}, err: transient},
		{name: "on_error skips a failed record", marking: MessageMarking{After: true, OnError: true}, err: transient, dropped: 1},
		{name: "permanent error stays unmarked", marking: MessageMarking{After: true}, err: permanent},
		{
			name:    "on_permanent_error skips a permanent failure",
			marking: MessageMarking{After: true, OnPermanentError: true},
			err:     permanent,
			dropped: 1,
		},
		{
			name:    "joined permanent errors count as dropped",
			marking: MessageMarking{After: true, OnPermanentError: true},
			err:     errors.Join(permanent, fmt.Errorf("destination: %w", permanent)),
			dropped: 1,
		},
		{
			name:    "permanent wrapper applies to the whole error",
			marking: MessageMarking{After: true, OnPermanentError: true},
			err:     fmt.Errorf("destination: %w", consumererror.NewPermanent(errors.Join(transient, errors.New("timeout")))),
			dropped: 1,
		},
		{
			name:    "mixed errors stay unmarked when no setting allows marking",
			marking: MessageMarking{After: true},
			err:     mixed,
		},
		{
			name:    "mixed errors stay unmarked when only permanent errors can mark",
			marking: MessageMarking{After: true, OnPermanentError: true},
			err:     fmt.Errorf("destinations: %w", errors.Join(permanent, mixed)),
		},
		{
			name:    "mixed errors stay unmarked when only retryable errors can mark",
			marking: MessageMarking{After: true, OnError: true},
			err:     mixed,
		},
		{
			name:    "mixed errors count as dropped when both settings allow marking",
			marking: MessageMarking{After: true, OnError: true, OnPermanentError: true},
			err:     mixed,
			dropped: 1,
		},
		{
			name:      "cancelled partition does not skip mixed errors",
			marking:   MessageMarking{After: true, OnError: true, OnPermanentError: true},
			err:       mixed,
			cancelled: true,
		},
		{name: "success is not dropped"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			set, tel, _ := mustNewSettings(t)
			cfg := createDefaultConfig().(*Config)
			cfg.MessageMarking = tc.marking
			cfg.ErrorBackOff.Enabled = false
			c, err := newFranzKafkaConsumer(cfg, set, nil, nil, nil)
			require.NoError(t, err)
			t.Cleanup(func() { c.telemetryBuilder.Shutdown() })

			ctx, cancel := context.WithCancelCause(t.Context())
			t.Cleanup(func() { cancel(nil) })
			if tc.cancelled {
				cancel(errors.New("stopping processing"))
			}
			partition := &pc{
				ctx:       ctx,
				cancel:    cancel,
				attrs:     attrs,
				logger:    zap.NewNop(),
				telemetry: newPartitionTelemetry(c.telemetryBuilder, attrs),
			}
			c.consumeMessage = func(context.Context, *kgo.Record, attribute.Set, *partitionTelemetry) error {
				return tc.err
			}

			got := c.handleMessage(partition, &kgo.Record{Topic: "test"})
			if tc.dropped > 0 || tc.err == nil {
				require.NoError(t, got)
			} else {
				require.ErrorIs(t, got, tc.err)
			}
			if tc.dropped == 0 {
				_, getErr := tel.GetMetric("otelcol_kafka_receiver_records_dropped")
				require.Error(t, getErr)
				return
			}
			metadatatest.AssertEqualKafkaReceiverRecordsDropped(t, tel, []metricdata.DataPoint[int64]{{
				Attributes: attrs,
				Value:      tc.dropped,
			}}, metricdatatest.IgnoreTimestamp())
		})
	}
}

// TestShouldMarkOnError proves a cancelled partition consumer marks nothing,
// whatever on_error and on_permanent_error allow. The record stays unmarked and
// is redelivered, and the next try marks it because the context is live again.
func TestShouldMarkOnError(t *testing.T) {
	permanent := consumererror.NewPermanent(errors.New("refused"))
	transient := errors.New("refused")
	mixed := errors.Join(permanent, transient)

	cases := []struct {
		name      string
		marking   MessageMarking
		err       error
		cancelled bool
		want      bool
	}{
		{
			name:    "permanent error marks while the partition is live",
			marking: MessageMarking{OnPermanentError: true},
			err:     permanent,
			want:    true,
		},
		{
			// The cancellation is checked first, so on_permanent_error does not
			// apply. A permanent error can hide a cancelled one, so this stays
			// unmarked and comes back instead.
			name:      "permanent error does not mark once cancelled",
			marking:   MessageMarking{OnPermanentError: true},
			err:       permanent,
			cancelled: true,
		},
		{
			name:    "transient error marks while the partition is live",
			marking: MessageMarking{OnError: true},
			err:     transient,
			want:    true,
		},
		{
			name:      "transient error does not mark once cancelled",
			marking:   MessageMarking{OnError: true},
			err:       transient,
			cancelled: true,
		},
		{
			name:    "permanent error does not mark with only on_error",
			marking: MessageMarking{OnError: true},
			err:     permanent,
		},
		{
			name:    "mixed error does not mark with only on_permanent_error",
			marking: MessageMarking{OnPermanentError: true},
			err:     mixed,
		},
		{
			name:    "mixed error does not mark with only on_error",
			marking: MessageMarking{OnError: true},
			err:     mixed,
		},
		{
			name:    "mixed error marks with on_error and on_permanent_error",
			marking: MessageMarking{OnError: true, OnPermanentError: true},
			err:     mixed,
			want:    true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancelCause(t.Context())
			t.Cleanup(func() { cancel(nil) })
			if tc.cancelled {
				cancel(errors.New("stopping processing"))
			}
			consumer := franzConsumer{config: &Config{MessageMarking: tc.marking}}

			require.Equal(t, tc.want, consumer.shouldMarkOnError(&pc{ctx: ctx}, tc.err))
		})
	}
}

func TestIsEntirelyPermanent(t *testing.T) {
	permanent := consumererror.NewPermanent(errors.New("refused"))
	transient := errors.New("refused")

	cases := []struct {
		name string
		err  error
		want bool
	}{
		{name: "nil", err: nil},
		{name: "transient", err: transient},
		{name: "permanent", err: permanent, want: true},
		{name: "wrapped permanent", err: fmt.Errorf("wrap: %w", permanent), want: true},
		{name: "empty join", err: emptyJoinError{}},
		{name: "permanent wrapper around empty join", err: consumererror.NewPermanent(emptyJoinError{}), want: true},
		{name: "all-permanent join", err: errors.Join(permanent, permanent), want: true},
		{name: "permanent wrapper around all-permanent join", err: consumererror.NewPermanent(errors.Join(permanent, permanent)), want: true},
		{name: "permanent wrapper around joined plain errors", err: consumererror.NewPermanent(errors.Join(transient, errors.New("timeout"))), want: true},
		{name: "wrapped permanent wrapper around joined plain errors", err: fmt.Errorf("wrap: %w", consumererror.NewPermanent(errors.Join(transient, errors.New("timeout")))), want: true},
		{name: "mixed join", err: errors.Join(permanent, transient)},
		{name: "wrapped mixed join", err: fmt.Errorf("wrap: %w", errors.Join(permanent, transient))},
		// Without reflect, a permanent wrapper around a mixed join cannot be told
		// from a permanent leaf inside the join, so it falls back to retryable.
		{name: "permanent wrapper around mixed join", err: consumererror.NewPermanent(errors.Join(permanent, transient))},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, isEntirelyPermanent(tc.err))
		})
	}
}

type emptyJoinError struct{}

func (emptyJoinError) Error() string   { return "empty join" }
func (emptyJoinError) Unwrap() []error { return nil }

// TestOffsetLagMetricSuppressedOnForcedRebalance verifies real consumer-group callbacks suppress lag while replacing an assignment.
func TestOffsetLagMetricSuppressedOnForcedRebalance(t *testing.T) {
	cases := []struct {
		name        string
		independent bool
	}{
		{name: "rebalance"},
		{name: "independent rebalance", independent: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newPartitionProcessingHarness(t, 1, func(cfg *Config) {
				cfg.PartitionProcessing.Independent = tc.independent
				cfg.ConsumerConfig.GroupRebalanceStrategies = []configkafka.GroupRebalanceStrategy{
					configkafka.RangeBalanceStrategy,
				}
			})

			gates := make(chan chan struct{}, 1)
			started := make(chan struct{}, 1)
			h.start(func(context.Context, *kgo.Record, attribute.Set, *partitionTelemetry) error {
				notify(started)
				gate := <-gates
				<-gate
				return nil
			})

			consume := func(value string, blocked bool) func() {
				gate := make(chan struct{})
				release := sync.OnceFunc(func() { close(gate) })
				t.Cleanup(release)
				gates <- gate
				h.produce(0, value)
				waitSignal(t, started, "record did not start processing")
				if !blocked {
					release()
				}
				return release
			}

			// Process one record so the initial assignment reports lag.
			consume("initial", false)
			h.waitOffsetLag()

			// Force three real rebalances through the franz-go callbacks.
			for range 3 {
				previous := h.assignment(0)
				release := consume("blocked", true)
				h.consumer.client.ForceRebalance()
				require.Eventually(
					t,
					func() bool { return previous.ctx.Err() != nil },
					5*time.Second,
					10*time.Millisecond,
					"previous partition assignment was not marked lost during rebalance",
				)

				// Revocation must hide the old assignment before its worker finishes.
				requireGaugeSamples(t, h.telemetry, "otelcol_kafka_receiver_offset_lag", "during forced rebalance")
				requireGaugeSamples(t, h.telemetry, "otelcol_kafka_receiver_current_offset", "during forced rebalance")
				release()
				h.waitAssignmentChanged(0, previous)

				// The replacement assignment reports lag after processing resumes.
				consume("replacement", false)
				h.waitOffsetLag()
			}
		})
	}
}

// TestOffsetLagMetricSuppressedDuringPartitionInactivity verifies inactive partitions stop reporting offset lag.
func TestOffsetLagMetricSuppressedDuringPartitionInactivity(t *testing.T) {
	const (
		topic               = "test"
		reassignedPartition = int32(0)
		stablePartition     = int32(1)
	)
	cases := []struct {
		name          string
		independent   bool
		fatal         bool
		terminalPause bool
	}{
		{name: "partition lost", fatal: true},
		{name: "partition revoked"},
		{name: "terminal pause", terminalPause: true},
		{name: "independent partition lost", independent: true, fatal: true},
		{name: "independent partition revoked", independent: true},
		{name: "independent terminal pause", independent: true, terminalPause: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			kafkaClient, cfg := mustNewFakeCluster(t, kfake.SeedTopics(2, topic))
			cfg.PartitionProcessing = PartitionProcessing{
				Independent: tc.independent,
				MaxPrefetch: MaxPrefetchConfig{Batches: 1},
			}
			cfg.MessageMarking = MessageMarking{
				After:            true,
				OnPermanentError: false,
			}
			settings, tel, _ := mustNewSettings(t)

			// mock consumer func
			consumeFn := func(component.Host, *receiverhelper.ObsReport, *metadata.TelemetryBuilder) (consumeMessageFunc, error) {
				return func(_ context.Context, record *kgo.Record, _ attribute.Set, _ *partitionTelemetry) error {
					if record.Partition == reassignedPartition && record.Offset == 2 {
						// trigger a terminal partition pause
						return consumererror.NewPermanent(errors.New("permanent processing error"))
					}
					return nil
				}, nil
			}
			c, err := newFranzKafkaConsumer(cfg, settings, []string{topic}, nil, consumeFn)
			require.NoError(t, err)
			t.Cleanup(c.telemetryBuilder.Shutdown)
			c.client = kafkaClient
			c.consumeMessage, err = consumeFn(nil, nil, c.telemetryBuilder)
			require.NoError(t, err)

			process := func(pc *pc, partition int32, highWatermark int64, offsets ...int64) partitionBatchResult {
				// create records for each offsets
				records := make([]*kgo.Record, 0, len(offsets))
				for _, offset := range offsets {
					records = append(records, &kgo.Record{
						Topic:     topic,
						Partition: partition,
						Offset:    offset,
					})
				}
				return c.processPartitionBatch(pc, kgo.FetchTopicPartition{
					Topic: topic,
					FetchPartition: kgo.FetchPartition{
						Partition:     partition,
						HighWatermark: highWatermark,
						Records:       records,
					},
				})
			}

			// Keep one active partition reporting throughout every transition.
			// Multi-record batch so the observed offset (2) is non-zero and
			// distinct from the lag (5).
			c.assigned(t.Context(), kafkaClient, map[string][]int32{topic: {stablePartition}})
			stablePC := c.assignments[topicPartition{topic: topic, partition: stablePartition}]
			process(stablePC, stablePartition, 8, 0, 1, 2)
			stableLag := gaugeSample{Partition: int64(stablePartition), Value: 5}
			stableOffset := gaugeSample{Partition: int64(stablePartition), Value: 2}

			if tc.terminalPause {
				// Report lag before a partial batch terminally pauses partition 0.
				c.assigned(t.Context(), kafkaClient, map[string][]int32{topic: {reassignedPartition}})
				pausedPC := c.assignments[topicPartition{topic: topic, partition: reassignedPartition}]
				process(pausedPC, reassignedPartition, 6, 0, 1)
				requireGaugeSamples(t, tel, "otelcol_kafka_receiver_offset_lag", "before terminal pause",
					gaugeSample{Partition: int64(reassignedPartition), Value: 4},
					stableLag,
				)
				requireGaugeSamples(t, tel, "otelcol_kafka_receiver_current_offset", "before terminal pause",
					gaugeSample{Partition: int64(reassignedPartition), Value: 1},
					stableOffset,
				)

				// Process the record at offset 2 to trigger the permanent-error pause.
				result := process(pausedPC, reassignedPartition, 9, 2)
				require.True(t, result.terminal)
				require.Contains(t, kafkaClient.PauseFetchPartitions(nil)[topic], reassignedPartition)
				// only the stable partition should be reported
				requireGaugeSamples(t, tel, "otelcol_kafka_receiver_offset_lag", "after terminal pause", stableLag)
				requireGaugeSamples(t, tel, "otelcol_kafka_receiver_current_offset", "after terminal pause", stableOffset)
				return
			}

			// Replace partition 0 three times while the stable partition keeps reporting.
			var previous *pc
			for i := range 3 {
				c.assigned(t.Context(), kafkaClient, map[string][]int32{topic: {reassignedPartition}})
				current := c.assignments[topicPartition{topic: topic, partition: reassignedPartition}]
				if previous != nil {
					require.NotSame(t, previous, current)
				}

				// Offsets 0,1 avoid the offset==2 permanent error; last offset 1
				// stays non-zero and distinct from the lag
				lag := int64(i + 5)
				process(current, reassignedPartition, lag+2, 0, 1)
				requireGaugeSamples(t, tel, "otelcol_kafka_receiver_offset_lag",
					"before partition loss/revoke",
					// validate reassigned + stable partition
					gaugeSample{Partition: int64(reassignedPartition), Value: lag},
					stableLag,
				)
				requireGaugeSamples(t, tel, "otelcol_kafka_receiver_current_offset",
					"before partition loss/revoke",
					// validate reassigned + stable partition
					gaugeSample{Partition: int64(reassignedPartition), Value: 1},
					stableOffset,
				)

				// Hold worker shutdown so lag can be checked during loss or revocation.
				current.wg.Add(1)
				lostDone := make(chan struct{})
				go func() {
					defer close(lostDone)
					c.lost(t.Context(), nil, map[string][]int32{topic: {reassignedPartition}}, tc.fatal)
				}()
				releaseWorker := sync.OnceFunc(current.wg.Done)
				t.Cleanup(func() {
					releaseWorker()
					<-lostDone
				})
				require.Eventually(
					t,
					func() bool { return current.ctx.Err() != nil },
					5*time.Second,
					10*time.Millisecond,
					"previous partition assignment was not marked lost during rebalance",
				)

				// Revocation must hide partition 0 gauges before its worker finishes.
				requireGaugeSamples(t, tel, "otelcol_kafka_receiver_offset_lag", "during partition loss/revoke", stableLag)
				requireGaugeSamples(t, tel, "otelcol_kafka_receiver_current_offset", "during partition loss/revoke", stableOffset)
				releaseWorker()
				waitSignal(t, lostDone, "partition revocation did not finish")
				previous = current
			}
		})
	}
}

// TestResumePartitionsAfterRebalance verifies that partitions paused due to
// processing errors are resumed when they are reassigned after a rebalance.
func TestResumePartitionsAfterRebalance(t *testing.T) {
	topic := "otlp_spans"
	kafkaClient, cfg := mustNewFakeCluster(t, kfake.SeedTopics(1, topic))
	cfg.ConsumerConfig.GroupID = t.Name()
	cfg.MessageMarking = MessageMarking{
		After:   true,
		OnError: false, // errors are NOT marked -> triggers PauseFetchPartitions
	}
	cfg.ErrorBackOff = configretry.BackOffConfig{Enabled: false}

	var (
		consumeCount atomic.Int64
		shouldError  atomic.Bool
		errored      = make(chan struct{}, 1)
	)
	shouldError.Store(true)

	settings, tel, _ := mustNewSettings(t)
	consumeFn := func(component.Host, *receiverhelper.ObsReport, *metadata.TelemetryBuilder) (consumeMessageFunc, error) {
		return func(_ context.Context, _ *kgo.Record, _ attribute.Set, _ *partitionTelemetry) error {
			if shouldError.Load() {
				select {
				case errored <- struct{}{}:
				default:
				}
				return errors.New("simulated processing error")
			}
			consumeCount.Add(1)
			return nil
		}, nil
	}
	pausedPoint := func(value int64) []metricdata.DataPoint[int64] {
		return []metricdata.DataPoint[int64]{{
			Value: value,
			Attributes: attribute.NewSet(
				attribute.String("topic", topic),
				attribute.Int64("partition", 0),
			),
		}}
	}

	c, err := newFranzKafkaConsumer(cfg, settings, []string{topic}, nil, consumeFn)
	require.NoError(t, err)
	require.NoError(t, c.Start(t.Context(), componenttest.NewNopHost()))
	defer func() { require.NoError(t, c.Shutdown(t.Context())) }()

	// Produce a record to trigger the error path.
	traces := testdata.GenerateTraces(1)
	data, err := (&ptrace.ProtoMarshaler{}).MarshalTraces(traces)
	require.NoError(t, err)
	require.NoError(t, kafkaClient.ProduceSync(t.Context(), &kgo.Record{
		Topic: topic, Value: data,
	}).FirstErr())

	// Wait for the consume function to error at least once.
	select {
	case <-errored:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for consume error")
	}

	// Wait for PauseFetchPartitions to be called after the error
	// propagates through handleMessage -> the consume loop.
	require.EventuallyWithT(t, func(ct *assert.CollectT) {
		paused := c.client.PauseFetchPartitions(nil)
		assert.NotEmpty(ct, paused, "expected partition to be paused")
	}, 5*time.Second, 10*time.Millisecond)
	metadatatest.AssertEqualKafkaReceiverPartitionPaused(t, tel, pausedPoint(1), metricdatatest.IgnoreTimestamp())

	// Switch to success mode and simulate a cooperative-sticky rebalance:
	// the partition is lost (revoked) and then reassigned to the same consumer.
	shouldError.Store(false)
	partitions := map[string][]int32{topic: {0}}
	c.lost(t.Context(), nil, partitions, false)
	// Revocation ends the pause and the series with it: the gauge reports only
	// assigned partitions.
	_, err = tel.GetMetric("otelcol_kafka_receiver_partition_paused")
	require.Error(t, err)
	c.assigned(t.Context(), c.client, partitions)
	// The reassignment starts unpaused.
	metadatatest.AssertEqualKafkaReceiverPartitionPaused(t, tel, pausedPoint(0), metricdatatest.IgnoreTimestamp())

	// Produce new records after the resume. The client's internal fetch offset
	// has already advanced past the error record (offset 0), so we need fresh
	// records at offset 1+ for the consumer to pick up.
	// Without the fix, the partition stays paused and these records are never consumed.
	require.NoError(t, kafkaClient.ProduceSync(t.Context(), &kgo.Record{
		Topic: topic, Value: data,
	}).FirstErr())

	assert.Eventually(t, func() bool {
		return consumeCount.Load() == 1
	}, 5*time.Second, 50*time.Millisecond,
		"expected partition to resume consuming after rebalance, but it stayed paused")
	metadatatest.AssertEqualKafkaReceiverPartitionPaused(t, tel, pausedPoint(0), metricdatatest.IgnoreTimestamp())
}

// TestResumePartitionsAfterBackoff verifies that when a non-permanent error
// occurs with message_marking.after=true and message_marking.on_error=false,
// SetOffsets rewinds the fetch cursor to the failed record after inner retries
// are exhausted. On the next PollRecords call, the same record is retried,
// consistent with how a rebalance restarts from the last committed offset.
func TestResumePartitionsAfterBackoff(t *testing.T) {
	topic := "otlp_spans"
	kafkaClient, cfg := mustNewFakeCluster(t, kfake.SeedTopics(1, topic))
	cfg.ConsumerConfig.GroupID = t.Name()
	cfg.MessageMarking = MessageMarking{
		After:   true,
		OnError: false, // errors are NOT marked -> triggers SetOffsets rewind
	}
	cfg.ErrorBackOff = configretry.BackOffConfig{
		Enabled:             true,
		InitialInterval:     10 * time.Millisecond,
		MaxInterval:         50 * time.Millisecond,
		MaxElapsedTime:      100 * time.Millisecond, // exhaust inner retries quickly
		RandomizationFactor: 0,                      // deterministic for testing
		Multiplier:          1.5,
	}

	var (
		consumeCount atomic.Int64
		shouldError  atomic.Bool
		errored      = make(chan struct{}, 1)
	)
	shouldError.Store(true)

	settings, tel, logs := mustNewSettings(t)
	consumeFn := func(component.Host, *receiverhelper.ObsReport, *metadata.TelemetryBuilder) (consumeMessageFunc, error) {
		return func(_ context.Context, _ *kgo.Record, _ attribute.Set, _ *partitionTelemetry) error {
			if shouldError.Load() {
				select {
				case errored <- struct{}{}:
				default:
				}
				return errors.New("simulated transient error")
			}
			consumeCount.Add(1)
			return nil
		}, nil
	}

	c, err := newFranzKafkaConsumer(cfg, settings, []string{topic}, nil, consumeFn)
	require.NoError(t, err)
	require.NoError(t, c.Start(t.Context(), componenttest.NewNopHost()))
	defer func() { require.NoError(t, c.Shutdown(t.Context())) }()

	// Produce a single record to trigger the error -> rewind -> retry cycle.
	traces := testdata.GenerateTraces(1)
	data, err := (&ptrace.ProtoMarshaler{}).MarshalTraces(traces)
	require.NoError(t, err)
	require.NoError(t, kafkaClient.ProduceSync(t.Context(), &kgo.Record{
		Topic: topic, Value: data,
	}).FirstErr())

	// Wait for the consume function to error at least once.
	select {
	case <-errored:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for consume error")
	}

	// Keep failing until inner retries exhaust (MaxElapsedTime) and SetOffsets
	// rewinds the cursor to the failed record. Flipping earlier would let an
	// inner retry succeed and never exercise the rewind.
	require.Eventually(t, func() bool {
		return logs.FilterMessage("rewinding partition to retry failed record on next poll").Len() > 0
	}, 5*time.Second, 10*time.Millisecond, "expected a rewind after backoff exhaustion")

	// Switch to success mode. The next PollRecords call retries the record.
	shouldError.Store(false)

	assert.Eventually(t, func() bool {
		return consumeCount.Load() == 1
	}, 5*time.Second, 50*time.Millisecond,
		"expected the failed record to be retried after SetOffsets rewind, but it was not")

	// A rewind is not a pause. The assigned partition still reports 0.
	metadatatest.AssertEqualKafkaReceiverPartitionPaused(t, tel, []metricdata.DataPoint[int64]{{
		Value: 0,
		Attributes: attribute.NewSet(
			attribute.String("topic", topic),
			attribute.Int64("partition", 0),
		),
	}}, metricdatatest.IgnoreTimestamp())
}

// TestNoResumePartitionsAfterPermanentError verifies that when a permanent
// error occurs, the partition is paused but NOT automatically resumed even
// with error_backoff enabled. This is consistent with handleMessage which
// only retries non-permanent errors.
func TestNoResumePartitionsAfterPermanentError(t *testing.T) {
	topic := "otlp_spans"
	kafkaClient, cfg := mustNewFakeCluster(t, kfake.SeedTopics(1, topic))
	cfg.ConsumerConfig.GroupID = t.Name()
	cfg.MessageMarking = MessageMarking{
		After:            true,
		OnError:          false,
		OnPermanentError: false, // permanent errors are NOT marked -> triggers PauseFetchPartitions
	}
	cfg.ErrorBackOff = configretry.BackOffConfig{
		Enabled:             true,
		InitialInterval:     10 * time.Millisecond,
		MaxInterval:         50 * time.Millisecond,
		MaxElapsedTime:      5 * time.Second,
		RandomizationFactor: 0,
		Multiplier:          1.5,
	}

	var (
		consumeCount atomic.Int64
		errored      = make(chan struct{}, 1)
	)

	settings, _, _ := mustNewSettings(t)
	consumeFn := func(component.Host, *receiverhelper.ObsReport, *metadata.TelemetryBuilder) (consumeMessageFunc, error) {
		return func(_ context.Context, _ *kgo.Record, _ attribute.Set, _ *partitionTelemetry) error {
			consumeCount.Add(1)
			select {
			case errored <- struct{}{}:
			default:
			}
			return errors.Join(
				consumererror.NewPermanent(errors.New("first destination rejected the record")),
				consumererror.NewPermanent(errors.New("second destination rejected the record")),
			)
		}, nil
	}

	c, err := newFranzKafkaConsumer(cfg, settings, []string{topic}, nil, consumeFn)
	require.NoError(t, err)
	require.NoError(t, c.Start(t.Context(), componenttest.NewNopHost()))
	defer func() { require.NoError(t, c.Shutdown(t.Context())) }()

	// Produce a record to trigger the permanent error -> pause path.
	traces := testdata.GenerateTraces(1)
	data, err := (&ptrace.ProtoMarshaler{}).MarshalTraces(traces)
	require.NoError(t, err)
	require.NoError(t, kafkaClient.ProduceSync(t.Context(), &kgo.Record{
		Topic: topic, Value: data,
	}).FirstErr())

	// Wait for the consume function to error.
	select {
	case <-errored:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for consume error")
	}

	// Wait for PauseFetchPartitions to be called after the permanent error.
	require.EventuallyWithT(t, func(ct *assert.CollectT) {
		paused := c.client.PauseFetchPartitions(nil)
		assert.NotEmpty(ct, paused, "expected partition to be paused")
	}, 5*time.Second, 10*time.Millisecond)

	// Produce another record. If the partition were incorrectly resumed,
	// this would be consumed. With the fix, it stays paused.
	require.NoError(t, kafkaClient.ProduceSync(t.Context(), &kgo.Record{
		Topic: topic, Value: data,
	}).FirstErr())

	// Partition is confirmed paused, so the record cannot be consumed.
	assert.Equal(t, int64(1), consumeCount.Load(),
		"expected partition to remain paused after permanent error, but additional records were consumed")
}

func TestFranzConsumer_UseLeaderEpoch_Smoke(t *testing.T) {
	topic := "otlp_spans"
	kafkaClient, cfg := mustNewFakeCluster(t, kfake.SeedTopics(1, topic))
	cfg.ClientConfig.UseLeaderEpoch = false // <-- exercise the option
	cfg.ConsumerConfig.GroupID = t.Name()
	cfg.ConsumerConfig.AutoCommit = configkafka.AutoCommitConfig{Enable: true, Interval: 100 * time.Millisecond}

	var called atomic.Int64
	settings, _, _ := mustNewSettings(t)
	consumeFn := func(component.Host, *receiverhelper.ObsReport, *metadata.TelemetryBuilder) (consumeMessageFunc, error) {
		return func(_ context.Context, _ *kgo.Record, _ attribute.Set, _ *partitionTelemetry) error {
			called.Add(1)
			return nil
		}, nil
	}

	// produce a couple of records
	traces := testdata.GenerateTraces(5)
	data, err := (&ptrace.ProtoMarshaler{}).MarshalTraces(traces)
	require.NoError(t, err)
	rs := []*kgo.Record{
		{Topic: topic, Value: data},
		{Topic: topic, Value: data},
	}

	c, err := newFranzKafkaConsumer(cfg, settings, []string{topic}, nil, consumeFn)
	require.NoError(t, err)
	require.NoError(t, c.Start(t.Context(), componenttest.NewNopHost()))
	require.NoError(t, kafkaClient.ProduceSync(t.Context(), rs...).FirstErr())

	// wait briefly for consumption
	deadline := time.After(2 * time.Second)
	for called.Load() < 2 {
		select {
		case <-deadline:
			t.Fatalf("expected to consume 2 records, got %d", called.Load())
		case <-time.After(25 * time.Millisecond):
		}
	}

	require.NoError(t, c.Shutdown(t.Context()))
}

func TestMakeUseLeaderEpochAdjuster_ClearsEpoch(t *testing.T) {
	adj := makeClearLeaderEpochAdjuster()

	input := map[string]map[int32]kgo.Offset{
		"t": {
			0: kgo.NewOffset().At(42).WithEpoch(7),
			1: kgo.NewOffset().At(100), // no epoch set
		},
	}
	out, err := adj(t.Context(), input)
	require.NoError(t, err)

	require.Equal(t, kgo.NewOffset().At(42).WithEpoch(-1), out["t"][0])
	require.Equal(t, kgo.NewOffset().At(100).WithEpoch(-1), out["t"][1])
}

// TestExcludeTopicWithRegex tests that exclude_topic works correctly with regex topic patterns.
// It creates three topics (logs-a, logs-b, logs-c) matching the pattern ^logs-.*
// and excludes logs-a and logs-b using ^logs-(a|b)$, expecting only logs-c to be consumed.
func TestExcludeTopicWithRegex(t *testing.T) {
	// Create three topics: logs-a, logs-b, logs-c
	kafkaClient, cfg := mustNewFakeCluster(t,
		kfake.SeedTopics(1, "logs-a"),
		kfake.SeedTopics(1, "logs-b"),
		kfake.SeedTopics(1, "logs-c"),
	)
	cfg.ConsumerConfig.GroupID = t.Name()
	cfg.ConsumerConfig.AutoCommit = configkafka.AutoCommitConfig{Enable: true, Interval: 100 * time.Millisecond}

	// Prepare test data
	traces := testdata.GenerateTraces(5)
	data, err := (&ptrace.ProtoMarshaler{}).MarshalTraces(traces)
	require.NoError(t, err)

	// Produce records to all three topics
	rs := []*kgo.Record{
		{Topic: "logs-a", Value: data},
		{Topic: "logs-b", Value: data},
		{Topic: "logs-c", Value: data},
	}
	require.NoError(t, kafkaClient.ProduceSync(t.Context(), rs...).FirstErr())

	// Track which topics were consumed
	consumedTopics := make(map[string]int)
	var mu sync.Mutex
	var called atomic.Int64

	settings, _, _ := mustNewSettings(t)
	consumeFn := func(component.Host, *receiverhelper.ObsReport, *metadata.TelemetryBuilder) (consumeMessageFunc, error) {
		return func(_ context.Context, record *kgo.Record, _ attribute.Set, _ *partitionTelemetry) error {
			mu.Lock()
			consumedTopics[record.Topic]++
			mu.Unlock()
			called.Add(1)
			return nil
		}, nil
	}

	// Create consumer with regex topic pattern and exclude pattern
	c, err := newFranzKafkaConsumer(
		cfg,
		settings,
		[]string{"^logs-.*"},     // Match all logs-* topics
		[]string{"^logs-(a|b)$"}, // Exclude logs-a and logs-b
		consumeFn,
	)
	require.NoError(t, err)
	require.NoError(t, c.Start(t.Context(), componenttest.NewNopHost()))
	defer func() { require.NoError(t, c.Shutdown(t.Context())) }()

	// Wait for consumption (should only consume 1 record from logs-c)
	deadline := time.After(5 * time.Second)
	for called.Load() < 1 {
		select {
		case <-deadline:
			t.Fatalf("expected to consume 1 record, got %d", called.Load())
		case <-time.After(50 * time.Millisecond):
		}
	}

	// Give it a bit more time to ensure no other messages are consumed
	time.Sleep(500 * time.Millisecond)

	// Verify results
	mu.Lock()
	defer mu.Unlock()

	require.Equal(t, int64(1), called.Load(), "should consume exactly 1 record")
	require.Equal(t, 0, consumedTopics["logs-a"], "logs-a should be excluded")
	require.Equal(t, 0, consumedTopics["logs-b"], "logs-b should be excluded")
	require.Equal(t, 1, consumedTopics["logs-c"], "logs-c should be consumed")
}

func TestFranzConsumerBrokerCacheEvictOnDisconnect(t *testing.T) {
	testTel := componenttest.NewTelemetry()
	tb, err := metadata.NewTelemetryBuilder(testTel.NewTelemetrySettings())
	require.NoError(t, err)
	defer tb.Shutdown()

	c := &franzConsumer{
		telemetryBuilder: tb,
		brokerReadOpts:   make(map[brokerReadKey]metric.MeasurementOption),
	}
	meta := kgo.BrokerMetadata{NodeID: 1, Host: "broker1"}

	// Populate the broker read cache for both outcomes.
	c.OnBrokerRead(meta, 0, 0, time.Millisecond, time.Millisecond, nil)
	c.OnBrokerRead(meta, 0, 0, time.Millisecond, time.Millisecond, errors.New("oops"))
	require.Len(t, c.brokerReadOpts, 2)

	// Disconnect should evict both entries.
	c.OnBrokerDisconnect(meta, nil)
	require.Empty(t, c.brokerReadOpts)
}

// TestFetchErrorDoesNotDropOtherPartitions verifies that a fetch error on one
// partition does not discard records polled for other partitions in the same
// fetch. franz-go advances the cursor of every partition returned by a poll,
// so dropped records would be skipped once later offsets are committed.
func TestFetchErrorDoesNotDropOtherPartitions(t *testing.T) {
	for _, independent := range []bool{false, true} {
		t.Run(fmt.Sprintf("independent=%t", independent), func(t *testing.T) {
			const (
				topic   = "otlp_spans"
				records = 20
			)
			// A single broker returns both partitions in the same fetch response.
			_, cfg := mustNewFakeCluster(t, kfake.SeedTopics(2, topic), kfake.NumBrokers(1))
			cfg.ConsumerConfig.GroupID = t.Name()
			cfg.ConsumerConfig.AutoCommit.Interval = 100 * time.Millisecond
			cfg.PartitionProcessing.Independent = independent

			producer, err := kgo.NewClient(
				kgo.SeedBrokers(cfg.ClientConfig.Brokers...),
				kgo.RecordPartitioner(kgo.ManualPartitioner()),
				kgo.ProducerBatchCompression(kgo.NoCompression()),
				kgo.MaxVersions(kversion.V2_3_0()),
			)
			require.NoError(t, err)
			t.Cleanup(producer.Close)

			// Partition 0 fails to decompress on every fetch.
			produceUndecodableBatch(t, producer, topic, 0)

			var processed atomic.Int64
			settings, _, logs := mustNewSettings(t)
			consumeFn := func(component.Host, *receiverhelper.ObsReport, *metadata.TelemetryBuilder) (consumeMessageFunc, error) {
				return func(_ context.Context, r *kgo.Record, _ attribute.Set, _ *partitionTelemetry) error {
					if r.Partition == 1 {
						processed.Add(1)
					}
					return nil
				}, nil
			}
			c, err := newFranzKafkaConsumer(cfg, settings, []string{topic}, nil, consumeFn)
			require.NoError(t, err)
			require.NoError(t, c.Start(t.Context(), componenttest.NewNopHost()))
			defer func() { require.NoError(t, c.Shutdown(t.Context())) }()

			for range records {
				require.NoError(t, producer.ProduceSync(t.Context(),
					&kgo.Record{Topic: topic, Partition: 1, Value: []byte("x")}).FirstErr())
			}

			require.Eventually(t, func() bool {
				return logs.FilterMessage("consumer fetch error").
					FilterField(zap.Int64("partition", 0)).Len() > 0
			}, 5*time.Second, 10*time.Millisecond, "expected a fetch error on partition 0")

			assert.Eventually(t, func() bool {
				return processed.Load() == records
			}, 5*time.Second, 10*time.Millisecond,
				"records for partition 1 were dropped: processed %d of %d", processed.Load(), records)

			adm := kadm.NewClient(producer)
			assert.EventuallyWithT(t, func(ct *assert.CollectT) {
				committed, err := adm.FetchOffsets(t.Context(), cfg.ConsumerConfig.GroupID)
				require.NoError(ct, err)
				off, ok := committed.Lookup(topic, 1)
				require.True(ct, ok)
				assert.Equal(ct, processed.Load(), off.At)
			}, 5*time.Second, 50*time.Millisecond)
		})
	}
}

// produceUndecodableBatch writes a gzip-flagged batch whose payload is not
// gzip. kfake stores it as-is, and franz-go returns a non-retriable
// decompression error for the partition on every fetch.
func produceUndecodableBatch(t *testing.T, client *kgo.Client, topic string, partition int32) {
	t.Helper()
	now := time.Now().UnixMilli()
	b := kmsg.RecordBatch{
		PartitionLeaderEpoch: -1,
		Magic:                2,
		Attributes:           int16(kgo.CodecGzip),
		FirstTimestamp:       now,
		MaxTimestamp:         now,
		ProducerID:           -1,
		ProducerEpoch:        -1,
		FirstSequence:        -1,
		NumRecords:           1,
		Records:              []byte("not gzip"),
	}
	raw := b.AppendTo(nil)
	// Length excludes FirstOffset and Length; CRC covers everything after it.
	binary.BigEndian.PutUint32(raw[8:], uint32(len(raw)-12))
	binary.BigEndian.PutUint32(raw[17:], crc32.Checksum(raw[21:], crc32.MakeTable(crc32.Castagnoli)))

	rp := kmsg.NewProduceRequestTopicPartition()
	rp.Partition = partition
	rp.Records = raw
	rt := kmsg.NewProduceRequestTopic()
	rt.Topic = topic
	rt.Partitions = append(rt.Partitions, rp)
	req := kmsg.NewPtrProduceRequest()
	req.Acks = -1
	req.TimeoutMillis = 5000
	req.Topics = append(req.Topics, rt)

	resp, err := req.RequestWith(t.Context(), client)
	require.NoError(t, err)
	require.NoError(t, kerr.ErrorForCode(resp.Topics[0].Partitions[0].ErrorCode))
}

// TestOnDecompressTooLarge exercises the on_decompress_too_large consumer
// setting by calling handleDecompressTooLarge directly. Driving the error
// through a kfake cluster needs a fetch response holding a compressed batch
// whose decompressed size exceeds MaxDecompressBatchBytes, and kfake in the
// version pinned here rejects compressed ProduceRequests from raw clients,
// so the handler is exercised with a synthetic ErrDecompressTooLarge.
func TestOnDecompressTooLarge(t *testing.T) {
	const (
		topic     = "too_large"
		partition = int32(0)
		offset    = int64(41)
		next      = int64(43)
	)

	newConsumer := func(t *testing.T, action configkafka.OnDecompressTooLargeAction) (*franzConsumer, *componenttest.Telemetry, *observer.ObservedLogs) {
		t.Helper()
		cfg := createDefaultConfig().(*Config)
		cfg.ConsumerConfig.OnDecompressTooLarge = action
		settings, tel, logs := mustNewSettings(t)
		c, err := newFranzKafkaConsumer(cfg, settings, []string{topic}, nil, nil)
		require.NoError(t, err)
		return c, tel, logs
	}

	tooLarge := &kgo.ErrDecompressTooLarge{
		Topic:      topic,
		Partition:  partition,
		Offset:     offset,
		Epoch:      7,
		NextOffset: next,
	}

	t.Run("skip advances past the oversized batch", func(t *testing.T) {
		// The client must actually be consuming the partition, otherwise
		// SetOffsets is a no-op and the test would pass without proving
		// anything. The fake cluster is used so the partition is really
		// assigned and the fetch position can be read back.
		cluster, clientConfig := kafkatest.NewCluster(t, kfake.SeedTopics(1, topic))
		kafkaClient := mustNewClient(t, cluster)
		t.Cleanup(func() { deleteConsumerGroups(t, kafkaClient) })

		cfg := createDefaultConfig().(*Config)
		cfg.ClientConfig = clientConfig
		cfg.ConsumerConfig.GroupID = t.Name()
		cfg.ConsumerConfig.InitialOffset = "earliest"
		cfg.ConsumerConfig.MaxFetchWait = 10 * time.Millisecond
		cfg.ConsumerConfig.OnDecompressTooLarge = configkafka.OnDecompressTooLargeSkip
		settings, tel, logs := mustNewSettings(t)
		consumeFn := func(component.Host, *receiverhelper.ObsReport, *metadata.TelemetryBuilder) (consumeMessageFunc, error) {
			return func(context.Context, *kgo.Record, attribute.Set, *partitionTelemetry) error {
				return nil
			}, nil
		}
		c, err := newFranzKafkaConsumer(cfg, settings, []string{topic}, nil, consumeFn)
		require.NoError(t, err)
		require.NoError(t, c.Start(t.Context(), componenttest.NewNopHost()))
		defer func() { require.NoError(t, c.Shutdown(t.Context())) }()

		// Wait until the partition is assigned, otherwise the offset change
		// has nowhere to go.
		require.Eventually(t, func() bool {
			c.mu.RLock()
			defer c.mu.RUnlock()
			return c.assignments[topicPartition{topic: topic, partition: partition}] != nil
		}, 5*time.Second, 10*time.Millisecond, "partition was never assigned")

		c.handleDecompressTooLarge(t.Context(), tooLarge)

		// Skip must log the skip with the batch offsets and tell the
		// client to continue after the batch.
		require.Positive(t, logs.FilterMessage("skipping record batch that exceeds max_decompress_batch_bytes").Len(),
			"skip must log the dropped batch")
		entry := logs.FilterMessage("skipping record batch that exceeds max_decompress_batch_bytes").All()[0]
		require.Equal(t, offset, entry.ContextMap()["offset"])
		require.Equal(t, next, entry.ContextMap()["next_offset"])

		// The partition must end up fetching from the offset after the
		// oversized batch.
		require.Eventually(t, func() bool {
			return c.client.UncommittedOffsets()[topic][partition].Offset == next
		}, 5*time.Second, 10*time.Millisecond, "partition did not move past the oversized batch")

		// The metric must count the batch with action="skip".
		metadatatest.AssertEqualKafkaReceiverFetchErrDecompressTooLarge(t, tel, []metricdata.DataPoint[int64]{{
			Value: 1,
			Attributes: attribute.NewSet(
				attribute.String("topic", topic),
				attribute.Int64("partition", int64(partition)),
				attribute.String("action", "skip"),
			),
		}}, metricdatatest.IgnoreTimestamp())
	})

	t.Run("skip does not advance past records that are still being processed", func(t *testing.T) {
		// The offset change must not be applied while records of the same
		// partition are still in flight. Advancing the partition to the
		// offset after the oversized batch would let the commit that follows
		// mark those records as consumed even though they never reached the
		// pipeline.
		//
		// The independent partition worker is used here because it is the
		// path where records are in flight while the offset change arrives.
		consumer, kafkaClient, partitionConsumer, _ := newIndependentConsumer(t, topic, 1, MessageMarking{After: true}, false)
		consumer.config.ConsumerConfig.OnDecompressTooLarge = configkafka.OnDecompressTooLargeSkip

		// The worker owns the fetch position of its partition, so it needs
		// the mailbox the worker loop uses to carry offset changes.
		partitionConsumer.mailbox = newPartitionMailbox(
			partitionConsumer.ctx,
			consumer.config.PartitionProcessing.MaxPrefetch.Batches,
			consumer.config.PartitionProcessing.MaxPrefetch.Bytes,
		)
		partitionConsumer.mailbox.telemetry = partitionConsumer.telemetry

		// A record before the oversized batch is still being processed.
		entered := make(chan struct{}, 1)
		release := make(chan struct{})
		consumer.consumeMessage = func(_ context.Context, _ *kgo.Record, _ attribute.Set, _ *partitionTelemetry) error {
			entered <- struct{}{}
			<-release
			return nil
		}

		// The batch with the record that is still in flight.
		batch := kgo.FetchTopicPartition{Topic: topic}
		batch.Records = append(batch.Records, &kgo.Record{
			Topic: topic, Partition: 0, Offset: offset,
		})
		batch.HighWatermark = next

		done := make(chan partitionBatchResult, 1)
		go func() {
			done <- consumer.processPartitionBatch(partitionConsumer, batch)
		}()

		select {
		case <-entered:
		case <-time.After(10 * time.Second):
			t.Fatal("the record never reached the pipeline")
		}

		// The oversized batch is reported while the record above is still in
		// flight.
		consumer.handleDecompressTooLarge(t.Context(), tooLarge)

		// The partition must not have moved past the oversized batch yet,
		// because the record before it has not been processed. Moving it now
		// would let the commit that follows mark that record as consumed
		// even though it never reached the pipeline.
		for _, markedOffset := range kafkaClient.MarkedOffsets()[topic] {
			require.NotEqual(t, next, markedOffset.Offset,
				"the partition moved past the oversized batch while a record was still in flight")
		}

		// The change waits for the worker, which applies it once the records
		// it holds are processed.
		require.Eventually(t, func() bool {
			return partitionConsumer.mailbox.hasPendingOffsetChange()
		}, 5*time.Second, 10*time.Millisecond, "the offset change was not handed to the partition worker")

		// Let the record finish.
		close(release)
		<-done
	})

	t.Run("stall takes no action", func(t *testing.T) {
		c, tel, logs := newConsumer(t, configkafka.OnDecompressTooLargeStall)
		// No client on purpose: stall must not touch the franz client.

		c.handleDecompressTooLarge(t.Context(), tooLarge)

		require.Zero(t, logs.FilterMessage("skipping record batch that exceeds max_decompress_batch_bytes").Len(),
			"stall must not log a skip")
		metadatatest.AssertEqualKafkaReceiverFetchErrDecompressTooLarge(t, tel, []metricdata.DataPoint[int64]{{
			Value: 1,
			Attributes: attribute.NewSet(
				attribute.String("topic", topic),
				attribute.Int64("partition", int64(partition)),
				attribute.String("action", "stall"),
			),
		}}, metricdatatest.IgnoreTimestamp())
	})

	t.Run("fatal reports a permanent status error", func(t *testing.T) {
		c, tel, _ := newConsumer(t, configkafka.OnDecompressTooLargeFatal)

		events := make(chan *componentstatus.Event, 4)
		c.host = &statusReporterHost{report: func(e *componentstatus.Event) { events <- e }}

		c.handleDecompressTooLarge(t.Context(), tooLarge)

		select {
		case e := <-events:
			require.Equal(t, componentstatus.StatusFatalError, e.Status())
			require.ErrorIs(t, e.Err(), tooLarge)
		default:
			t.Fatal("expected a fatal status event from the fatal action")
		}
		metadatatest.AssertEqualKafkaReceiverFetchErrDecompressTooLarge(t, tel, []metricdata.DataPoint[int64]{{
			Value: 1,
			Attributes: attribute.NewSet(
				attribute.String("topic", topic),
				attribute.Int64("partition", int64(partition)),
				attribute.String("action", "fatal"),
			),
		}}, metricdatatest.IgnoreTimestamp())
	})
}
