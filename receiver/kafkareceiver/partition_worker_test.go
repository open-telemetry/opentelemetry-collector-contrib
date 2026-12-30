// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package kafkareceiver

import (
	"bytes"
	"context"
	"errors"
	"runtime"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/twmb/franz-go/pkg/kfake"
	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/config/configretry"
	"go.opentelemetry.io/collector/consumer/consumererror"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/sdk/metric/metricdata/metricdatatest"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/kafkareceiver/internal/metadatatest"
)

// TestClearPauseReasons proves fetch resumes only after the last pause reason is cleared.
func TestClearPauseReasons(t *testing.T) {
	cases := []struct {
		name          string
		current       partitionPauseReason
		clear         partitionPauseReason
		wantResume    bool
		wantRemaining partitionPauseReason
	}{
		{
			name:  "does not resume without matching reason",
			clear: partitionPauseBackpressure,
		},
		{
			name:          "resumes after final reason clears",
			current:       partitionPauseBackpressure,
			clear:         partitionPauseBackpressure,
			wantResume:    true,
			wantRemaining: 0,
		},
		{
			name:          "does not resume while another reason remains",
			current:       partitionPauseBackpressure | partitionPauseRewind,
			clear:         partitionPauseBackpressure,
			wantRemaining: partitionPauseRewind,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			partitionConsumer := &pc{}
			partitionConsumer.pauseReasons.Store(uint32(tc.current))

			require.Equal(t, tc.wantResume, partitionConsumer.clearPauseReasons(tc.clear))
			require.Equal(t, uint32(tc.wantRemaining), partitionConsumer.pauseReasons.Load())
		})
	}
}

// TestProcessPartitionBatchStopsWhenCancelled checks that the batch loop stops
// once the partition consumer is cancelled, so the rest of the batch stays
// unmarked. A revocation hands it to the next owner, a shutdown to the next run.
func TestProcessPartitionBatchStopsWhenCancelled(t *testing.T) {
	const topic = "test"
	const records = 10

	cases := []struct {
		name             string
		independent      bool
		marking          MessageMarking
		shutdown         bool
		cancelBeforeLoop bool
		wantConsumed     int
		wantMarkedOffset int64
	}{
		{
			// The default marks a record before processing it, so nothing but
			// the loop itself keeps the rest of the batch from being marked.
			name:             "legacy default marking",
			wantConsumed:     1,
			wantMarkedOffset: 1,
		},
		{
			name:             "independent default marking",
			independent:      true,
			wantConsumed:     1,
			wantMarkedOffset: 1,
		},
		{
			// on_error marks records the pipeline refused, but a cancelled
			// record was never offered to it, so the interrupted one stays
			// unmarked too.
			name:             "legacy after marking with on_error",
			marking:          MessageMarking{After: true, OnError: true},
			wantConsumed:     1,
			wantMarkedOffset: -1,
		},
		{
			name:             "independent after marking with on_error",
			independent:      true,
			marking:          MessageMarking{After: true, OnError: true},
			wantConsumed:     1,
			wantMarkedOffset: -1,
		},
		{
			// Cancelled before the first record: nothing is consumed and
			// nothing is marked, so the whole batch is redelivered.
			name:             "cancelled before the first record",
			cancelBeforeLoop: true,
			wantConsumed:     0,
			wantMarkedOffset: -1,
		},
		{
			// Shutdown reaches this loop as a cancelled context, not as a
			// closed c.closing: triggerShutdown closes c.closing, closes the
			// client, and franz-go then calls lost(), which cancels. So a
			// pending shutdown must not change the outcome here. Reading
			// c.closing to finish the batch instead would mark records against
			// a context that is already cancelled, and the next run would never
			// see them again.
			name:             "pending shutdown does not resume the batch",
			shutdown:         true,
			wantConsumed:     1,
			wantMarkedOffset: 1,
		},
		{
			name:             "independent pending shutdown does not resume the batch",
			independent:      true,
			shutdown:         true,
			wantConsumed:     1,
			wantMarkedOffset: 1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			kafkaClient, cfg := mustNewMarkedFakeCluster(t, kfake.SeedTopics(1, topic))
			cfg.PartitionProcessing.Independent = tc.independent
			cfg.MessageMarking = tc.marking
			settings, _, _ := mustNewSettings(t)
			consumer, err := newFranzKafkaConsumer(cfg, settings, []string{topic}, nil, nil)
			require.NoError(t, err)
			consumer.client = kafkaClient
			consumePartition(t, kafkaClient, topic)
			if tc.shutdown {
				close(consumer.closing)
			}

			ctx, cancel := context.WithCancelCause(t.Context())
			t.Cleanup(func() { cancel(nil) })
			partitionConsumer := &pc{
				logger: settings.Logger,
				ctx:    ctx,
				cancel: cancel,
				attrs:  attribute.NewSet(),
			}
			consumer.assignments[topicPartition{topic: topic, partition: 0}] = partitionConsumer

			// Stands in for lost(), which cancels the partition context before
			// it waits for the in-flight call.
			cancelPartition := func() {
				partitionConsumer.cancelContext(errors.New("stopping processing"))
			}
			if tc.cancelBeforeLoop {
				cancelPartition()
			}

			consumed := 0
			consumer.consumeMessage = func(msgCtx context.Context, _ *kgo.Record, _ attribute.Set, _ *partitionTelemetry) error {
				consumed++
				if consumed == 1 && !tc.cancelBeforeLoop {
					cancelPartition()
				}
				return msgCtx.Err()
			}

			batch := kgo.FetchTopicPartition{Topic: topic}
			for i := range records {
				batch.Records = append(batch.Records, &kgo.Record{
					Topic: topic, Partition: 0, Offset: int64(i),
				})
			}
			batch.HighWatermark = records

			consumer.processPartitionBatch(partitionConsumer, batch)

			require.Equal(t, tc.wantConsumed, consumed,
				"records sent to the pipeline")
			marked := kafkaClient.MarkedOffsets()[topic]
			if tc.wantMarkedOffset < 0 {
				// Nothing counted as processed, so nothing may be marked and
				// there is no lag to report.
				require.Empty(t, marked, "an unprocessed batch must stay unmarked")
				return
			}
			require.Len(t, marked, 1)
			require.Equal(t, tc.wantMarkedOffset, marked[0].Offset,
				"marked records are committed and never redelivered")

			// The loop breaks instead of returning, so the records it did
			// process still report their lag.
			require.True(t, partitionConsumer.offsetLagReportable.Load(),
				"a partition that processed records reports its lag")
			require.Equal(t, (records-1)-(tc.wantMarkedOffset-1),
				partitionConsumer.offsetLag.Load())
		})
	}
}

func TestProcessPartitionBatchMarkOwnership(t *testing.T) {
	const topic = "test"
	cases := []struct {
		name        string
		independent bool
		after       bool
		owner       bool
		wantMarked  bool
	}{
		{
			name:       "legacy marks after assignment changes",
			wantMarked: true,
		},
		{
			name:       "legacy after marks after assignment changes",
			after:      true,
			wantMarked: true,
		},
		{
			name:        "independent skips after assignment changes",
			independent: true,
		},
		{
			name:        "independent after skips after assignment changes",
			independent: true,
			after:       true,
		},
		{
			name:        "independent marks while owner",
			independent: true,
			owner:       true,
			wantMarked:  true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			kafkaClient, cfg := mustNewMarkedFakeCluster(t, kfake.SeedTopics(1, topic))
			cfg.PartitionProcessing.Independent = tc.independent
			cfg.MessageMarking.After = tc.after
			settings, _, _ := mustNewSettings(t)
			consumer, err := newFranzKafkaConsumer(cfg, settings, []string{topic}, nil, nil)
			require.NoError(t, err)
			consumer.client = kafkaClient
			consumePartition(t, kafkaClient, topic)
			consumer.consumeMessage = func(context.Context, *kgo.Record, attribute.Set, *partitionTelemetry) error {
				return nil
			}

			ctx, cancel := context.WithCancelCause(t.Context())
			t.Cleanup(func() { cancel(nil) })
			partitionConsumer := &pc{
				ctx:    ctx,
				cancel: cancel,
				attrs:  attribute.NewSet(),
			}
			if tc.owner {
				consumer.assignments[topicPartition{topic: topic, partition: 0}] = partitionConsumer
			}

			batch := mailboxBatch(10)
			batch.Topic = topic
			batch.Records[0].Topic = topic
			batch.Records[0].Partition = 0
			consumer.processPartitionBatch(partitionConsumer, batch)

			marked := kafkaClient.MarkedOffsets()[topic]
			if tc.wantMarked {
				require.NotEmpty(t, marked)
				return
			}
			require.Empty(t, marked)
		})
	}
}

func TestProcessPartitionBatchMaxInFlight(t *testing.T) {
	const topic = "test"
	const inFlight = 4
	cases := []struct {
		name string
		// failAt is the offset that fails, or -1 when every record succeeds.
		failAt     int64
		records    int
		wantRewind int64
		wantMarked int64
	}{
		{
			name:       "overlaps Consume calls and marks the whole batch",
			failAt:     -1,
			wantRewind: -1,
			wantMarked: inFlight,
		},
		{
			name:       "marks the successful prefix and rewinds when a record fails",
			failAt:     1,
			wantRewind: 1,
			wantMarked: 1,
		},
		{
			name:       "stops starting calls and marks nothing when the first record fails",
			records:    2 * inFlight,
			failAt:     0,
			wantRewind: 0,
			wantMarked: -1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			records := tc.records
			if records == 0 {
				records = inFlight
			}
			consumer, kafkaClient, partitionConsumer, telemetry := newMaxInFlightConsumer(t, inFlight)
			entered := make(chan struct{}, records+1)
			releases := make([]chan struct{}, records)
			for i := range releases {
				releases[i] = make(chan struct{})
			}
			calls := make([]atomic.Int64, records)
			consumer.consumeMessage = func(_ context.Context, record *kgo.Record, _ attribute.Set, _ *partitionTelemetry) error {
				calls[record.Offset].Add(1)
				entered <- struct{}{}
				<-releases[record.Offset]
				if record.Offset == tc.failAt {
					return errors.New("boom")
				}
				return nil
			}

			done := make(chan partitionBatchResult, 1)
			go func() {
				done <- consumer.processPartitionBatch(partitionConsumer, offsetBatch(records))
			}()

			// Every in-flight call must be inside Consume before any returns.
			// This proves the overlap.
			timeout := time.After(10 * time.Second)
			for range inFlight {
				select {
				case <-entered:
				case <-timeout:
					t.Fatalf("fewer than %d Consume calls overlapped", inFlight)
				}
			}
			metadatatest.AssertEqualKafkaReceiverPartitionInFlightRecords(t, telemetry, []metricdata.DataPoint[int64]{{Value: inFlight}}, metricdatatest.IgnoreTimestamp())
			if records > inFlight {
				requireNoEntry(t, entered, "started more than max_in_flight calls")
			}
			if tc.failAt == 0 {
				close(releases[0])
				requireNoEntry(t, entered, "started a call after a record failed")
				for _, ch := range releases[1:] {
					close(ch)
				}
			} else {
				for _, ch := range releases {
					close(ch)
				}
			}

			result := <-done
			metadatatest.AssertEqualKafkaReceiverPartitionInFlightRecords(t, telemetry, []metricdata.DataPoint[int64]{{}}, metricdatatest.IgnoreTimestamp())
			if tc.wantRewind < 0 {
				require.Nil(t, result.rewindRecord)
			} else {
				require.NotNil(t, result.rewindRecord)
				require.Equal(t, tc.wantRewind, result.rewindRecord.Offset)
			}

			marked := kafkaClient.MarkedOffsets()[topic]
			if tc.wantMarked < 0 {
				require.Empty(t, marked)
			} else {
				require.Len(t, marked, 1)
				require.Equal(t, tc.wantMarked, marked[0].Offset)
			}
			if tc.failAt >= 0 {
				require.Equal(t, int64(1), calls[tc.failAt].Load())
			}
			if tc.failAt == 1 {
				require.Equal(t, int64(1), calls[2].Load())
				require.Equal(t, int64(1), calls[3].Load())
			}
			if tc.failAt < 0 {
				requireNoEntry(t, entered, "started extra Consume calls after the batch returned")
			}
		})
	}
}

func TestProcessPartitionBatchMaxInFlightBytes(t *testing.T) {
	cases := []struct {
		name string
		// sizes is the key plus value size of each record, by offset.
		sizes []int
		// bytes is the max_in_flight.bytes cap.
		bytes int
		// waves lists the offsets that must be in Consume together, in order.
		waves [][]int64
	}{
		{
			name:  "byte cap limits calls below the record cap",
			sizes: []int{10, 10, 10, 10},
			bytes: 20 + 2*recordOverhead,
			waves: [][]int64{{0, 1}, {2, 3}},
		},
		{
			name:  "record above the byte cap runs alone",
			sizes: []int{10, 10},
			bytes: 9 + recordOverhead,
			waves: [][]int64{{0}, {1}},
		},
		{
			name:  "record above the byte cap waits for the window to drain and blocks later records",
			sizes: []int{4, 20, 4},
			bytes: 10 + recordOverhead,
			waves: [][]int64{{0}, {1}, {2}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// The record cap is above the batch size, so only bytes can limit.
			consumer, _, partitionConsumer, telemetry := newMaxInFlightConsumer(t, 2*len(tc.sizes))
			consumer.config.PartitionProcessing.MaxInFlight.Bytes = tc.bytes
			entered := make(chan int64, len(tc.sizes))
			release := make([]chan struct{}, len(tc.sizes))
			for i := range release {
				release[i] = make(chan struct{})
			}
			consumer.consumeMessage = func(_ context.Context, r *kgo.Record, _ attribute.Set, _ *partitionTelemetry) error {
				entered <- r.Offset
				<-release[r.Offset]
				return nil
			}
			batch := offsetBatch(len(tc.sizes))
			for i, r := range batch.Records {
				// Key and value both count towards the size.
				r.Key = make([]byte, tc.sizes[i]/2)
				r.Value = make([]byte, tc.sizes[i]-tc.sizes[i]/2)
			}

			done := make(chan partitionBatchResult, 1)
			go func() { done <- consumer.processPartitionBatch(partitionConsumer, batch) }()

			// Each wave must fill the cap again once the previous one releases. A
			// leaked byte count would shrink the later waves.
			for _, wave := range tc.waves {
				got := make([]int64, 0, len(wave))
				for range wave {
					select {
					case offset := <-entered:
						got = append(got, offset)
					case <-time.After(10 * time.Second):
						t.Fatalf("calls for offsets %v did not all start, got %v", wave, got)
					}
				}
				metadatatest.AssertEqualKafkaReceiverPartitionInFlightRecords(t, telemetry, []metricdata.DataPoint[int64]{{Value: int64(len(wave))}}, metricdatatest.IgnoreTimestamp())
				require.ElementsMatch(t, wave, got)
				requireNoEntry(t, entered, "started more calls than the byte cap allows")
				for _, offset := range wave {
					close(release[offset])
				}
			}
			require.Nil(t, (<-done).rewindRecord)
		})
	}
}

func TestProcessPartitionBatchPrefixMark(t *testing.T) {
	const topic = "test"
	const inFlight = 4
	const records = 8
	consumer, kafkaClient, partitionConsumer, _ := newMaxInFlightConsumer(t, inFlight)
	entered := make(chan struct{}, records+1)
	releases := make([]chan struct{}, records)
	for i := range releases {
		releases[i] = make(chan struct{})
	}
	consumer.consumeMessage = func(_ context.Context, record *kgo.Record, _ attribute.Set, _ *partitionTelemetry) error {
		entered <- struct{}{}
		<-releases[record.Offset]
		return nil
	}

	done := make(chan partitionBatchResult, 1)
	go func() {
		done <- consumer.processPartitionBatch(partitionConsumer, offsetBatch(records))
	}()

	timeout := time.After(10 * time.Second)
	for range inFlight {
		select {
		case <-entered:
		case <-timeout:
			t.Fatalf("fewer than %d Consume calls overlapped", inFlight)
		}
	}
	requireNoEntry(t, entered, "started more than max_in_flight calls")
	require.Empty(t, kafkaClient.MarkedOffsets()[topic], "must not mark while the first wave is still in Consume")

	for i := range inFlight {
		close(releases[i])
	}
	for range inFlight {
		select {
		case <-entered:
		case <-timeout:
			t.Fatal("second wave did not start")
		}
	}

	marked := kafkaClient.MarkedOffsets()[topic]
	require.Len(t, marked, 1)
	require.Equal(t, int64(inFlight), marked[0].Offset)

	for i := inFlight; i < records; i++ {
		close(releases[i])
	}
	result := <-done
	require.Nil(t, result.rewindRecord)
	marked = kafkaClient.MarkedOffsets()[topic]
	require.Len(t, marked, 1)
	require.Equal(t, int64(records), marked[0].Offset)
}

func TestProcessPartitionBatchSkipConsume(t *testing.T) {
	const (
		topic    = "test"
		inFlight = 2
	)

	t.Run("rewind skips later success", func(t *testing.T) {
		consumer, kafkaClient, partitionConsumer, _ := newMaxInFlightConsumer(t, inFlight)
		entered := make(chan struct{}, 8)
		releases := make([]chan struct{}, 5)
		for i := range releases {
			releases[i] = make(chan struct{})
		}
		var failAt atomic.Int64
		failAt.Store(2)
		var secondBatch atomic.Bool
		calls := make([]atomic.Int64, 5)
		consumer.consumeMessage = func(_ context.Context, record *kgo.Record, _ attribute.Set, _ *partitionTelemetry) error {
			calls[record.Offset].Add(1)
			if !secondBatch.Load() {
				entered <- struct{}{}
				<-releases[record.Offset]
			}
			if record.Offset == failAt.Load() {
				return errors.New("boom")
			}
			return nil
		}

		done := make(chan partitionBatchResult, 1)
		go func() {
			done <- consumer.processPartitionBatch(partitionConsumer, offsetBatch(5))
		}()

		timeout := time.After(10 * time.Second)
		for range inFlight {
			select {
			case <-entered:
			case <-timeout:
				t.Fatal("first pair did not start")
			}
		}
		close(releases[0])
		close(releases[1])
		for range inFlight {
			select {
			case <-entered:
			case <-timeout:
				t.Fatal("second pair did not start")
			}
		}
		requireNoEntry(t, entered, "started offset 4 before the hole failed")
		// Offset 4 may start if record 3 frees a slot before record 2 fails.
		// Later asserts do not read that offset.
		close(releases[2])
		close(releases[3])
		close(releases[4])

		result := <-done
		require.NotNil(t, result.rewindRecord)
		require.Equal(t, int64(2), result.rewindRecord.Offset)
		marked := kafkaClient.MarkedOffsets()[topic]
		require.Len(t, marked, 1)
		require.Equal(t, int64(2), marked[0].Offset)
		require.Equal(t, int64(1), calls[2].Load())
		require.Equal(t, int64(1), calls[3].Load())

		secondBatch.Store(true)
		result = consumer.processPartitionBatch(partitionConsumer, offsetBatchFrom(2, 3))
		require.NotNil(t, result.rewindRecord)
		require.Equal(t, int64(1), calls[3].Load(), "same-worker rewind must not Consume offset 3 again")

		failAt.Store(-1)
		result = consumer.processPartitionBatch(partitionConsumer, offsetBatchFrom(2, 3))
		require.Nil(t, result.rewindRecord)
		require.Equal(t, int64(1), calls[3].Load())
		require.Nil(t, partitionConsumer.skipConsume)
		marked = kafkaClient.MarkedOffsets()[topic]
		require.Len(t, marked, 1)
		require.Equal(t, int64(5), marked[0].Offset)
	})

	t.Run("pause does not remember", func(t *testing.T) {
		consumer, _, partitionConsumer, telemetry := newMaxInFlightConsumer(t, inFlight)
		consumer.config.ErrorBackOff.Enabled = false
		entered := make(chan struct{}, 8)
		releases := make([]chan struct{}, 5)
		for i := range releases {
			releases[i] = make(chan struct{})
		}
		calls := make([]atomic.Int64, 5)
		consumer.consumeMessage = func(_ context.Context, record *kgo.Record, _ attribute.Set, _ *partitionTelemetry) error {
			calls[record.Offset].Add(1)
			entered <- struct{}{}
			<-releases[record.Offset]
			if record.Offset == 2 {
				return errors.New("boom")
			}
			return nil
		}

		done := make(chan partitionBatchResult, 1)
		go func() {
			done <- consumer.processPartitionBatch(partitionConsumer, offsetBatch(5))
		}()

		timeout := time.After(10 * time.Second)
		for range inFlight {
			select {
			case <-entered:
			case <-timeout:
				t.Fatal("first pair did not start")
			}
		}
		close(releases[0])
		close(releases[1])
		for range inFlight {
			select {
			case <-entered:
			case <-timeout:
				t.Fatal("second pair did not start")
			}
		}
		// Offset 4 may start if record 3 frees a slot before record 2 fails.
		// Later asserts do not read that offset.
		close(releases[2])
		close(releases[3])
		close(releases[4])

		result := <-done
		require.True(t, result.terminal)
		require.Nil(t, result.rewindRecord)
		require.Equal(t, int64(1), calls[3].Load())
		require.Nil(t, partitionConsumer.skipConsume, "pause path must not remember finished offsets")
		metadatatest.AssertEqualKafkaReceiverPartitionPaused(t, telemetry, []metricdata.DataPoint[int64]{{Value: 1}}, metricdatatest.IgnoreTimestamp())
	})

	t.Run("later fail drops prefix skip", func(t *testing.T) {
		consumer, kafkaClient, partitionConsumer, _ := newMaxInFlightConsumer(t, inFlight)
		partitionConsumer.skipConsume = map[int64]bool{3: false}
		calls := make([]atomic.Int64, 5)
		consumer.consumeMessage = func(_ context.Context, record *kgo.Record, _ attribute.Set, _ *partitionTelemetry) error {
			calls[record.Offset].Add(1)
			if record.Offset == 4 {
				return errors.New("boom")
			}
			return nil
		}

		result := consumer.processPartitionBatch(partitionConsumer, offsetBatchFrom(2, 3))
		require.NotNil(t, result.rewindRecord)
		require.Equal(t, int64(4), result.rewindRecord.Offset)
		require.Equal(t, int64(0), calls[3].Load())
		_, skipped3 := partitionConsumer.skipConsume[3]
		require.False(t, skipped3)
		marked := kafkaClient.MarkedOffsets()[topic]
		require.Len(t, marked, 1)
		require.Equal(t, int64(4), marked[0].Offset)
	})
}

func TestProcessPartitionBatchMixedErrorBackoff(t *testing.T) {
	for _, tc := range []struct {
		name   string
		rewind bool
	}{
		{name: "retry in the same call"},
		{name: "rewind after backoff expires", rewind: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			consumer, kafkaClient, partitionConsumer, telemetry := newMaxInFlightConsumer(t, 1)
			consumer.config.MessageMarking.OnPermanentError = true
			if !tc.rewind {
				consumer.config.ErrorBackOff.MaxElapsedTime = 0
			}
			mixed := consumererror.NewDownstream(errors.Join(
				consumererror.NewPermanent(errors.New("first destination rejected the record")),
				errors.New("second destination is unavailable"),
			))
			attempts := 0
			consumer.consumeMessage = func(context.Context, *kgo.Record, attribute.Set, *partitionTelemetry) error {
				attempts++
				if attempts == 1 {
					return mixed
				}
				return nil
			}

			batch := offsetBatch(1)
			result := consumer.processPartitionBatch(partitionConsumer, batch)
			if tc.rewind {
				require.Equal(t, 1, attempts)
				require.Same(t, batch.Records[0], result.rewindRecord)
				require.Empty(t, kafkaClient.MarkedOffsets()[batch.Topic])
				result = consumer.processPartitionBatch(partitionConsumer, batch)
			}
			require.Nil(t, result.rewindRecord)
			require.False(t, result.terminal)
			require.Equal(t, 2, attempts)
			requireMarked(t, kafkaClient, 1)
			requireNoDropped(t, telemetry)
		})
	}
}

func TestProcessPartitionBatchSkippedBehindHole(t *testing.T) {
	const topic = "test"
	permanent := consumererror.NewPermanent(errors.New("refused"))
	mixed := consumererror.NewDownstream(errors.Join(permanent, errors.New("unavailable")))

	newConsumer := func(t *testing.T) (*franzConsumer, *kgo.Client, *pc, *componenttest.Telemetry, chan error) {
		consumer, kafkaClient, partitionConsumer, telemetry := newMaxInFlightConsumer(t, 2)
		consumer.config.MessageMarking.OnPermanentError = true
		release := make(chan error, 1)
		consumer.consumeMessage = func(_ context.Context, record *kgo.Record, _ attribute.Set, _ *partitionTelemetry) error {
			switch record.Offset {
			case 0:
				return <-release
			case 1:
				return permanent
			default:
				return nil
			}
		}
		return consumer, kafkaClient, partitionConsumer, telemetry, release
	}

	// first runs the batch, waits until offsets 1 and 2 are done behind the
	// blocked offset 0, then fails offset 0 and returns the batch result.
	first := func(t *testing.T, consumer *franzConsumer, partitionConsumer *pc, release chan error) partitionBatchResult {
		t.Helper()
		done := make(chan partitionBatchResult, 1)
		go func() { done <- consumer.processPartitionBatch(partitionConsumer, offsetBatch(3)) }()
		require.Eventually(t, func() bool {
			w := partitionConsumer.window
			w.mu.Lock()
			defer w.mu.Unlock()
			return len(w.entries) == 3 && w.entries[1].done && w.entries[2].done
		}, 10*time.Second, time.Millisecond, "offsets 1 and 2 did not finish behind the hole")
		release <- mixed
		select {
		case result := <-done:
			return result
		case <-time.After(10 * time.Second):
			t.Fatal("batch did not return")
			return partitionBatchResult{}
		}
	}

	t.Run("rewind counts on replay", func(t *testing.T) {
		consumer, kafkaClient, partitionConsumer, telemetry, release := newConsumer(t)
		result := first(t, consumer, partitionConsumer, release)
		require.NotNil(t, result.rewindRecord)
		require.Equal(t, int64(0), result.rewindRecord.Offset)
		require.Equal(t, map[int64]bool{1: true, 2: false}, partitionConsumer.skipConsume)
		require.Empty(t, kafkaClient.MarkedOffsets()[topic])
		requireNoDropped(t, telemetry)

		release <- nil
		result = consumer.processPartitionBatch(partitionConsumer, offsetBatch(3))
		require.Nil(t, result.rewindRecord)
		requireMarked(t, kafkaClient, 3)
		metadatatest.AssertEqualKafkaReceiverRecordsDropped(t, telemetry, []metricdata.DataPoint[int64]{{Value: 1}}, metricdatatest.IgnoreTimestamp())
	})

	t.Run("pause leaves it to the next owner", func(t *testing.T) {
		consumer, kafkaClient, partitionConsumer, telemetry, release := newConsumer(t)
		consumer.config.ErrorBackOff.Enabled = false
		result := first(t, consumer, partitionConsumer, release)
		require.True(t, result.terminal)
		require.Nil(t, partitionConsumer.skipConsume)
		require.Empty(t, kafkaClient.MarkedOffsets()[topic])
		requireNoDropped(t, telemetry)
		metadatatest.AssertEqualKafkaReceiverPartitionPaused(t, telemetry, []metricdata.DataPoint[int64]{{Value: 1}}, metricdatatest.IgnoreTimestamp())

		partitionConsumer.cancelContext(errors.New("stopping processing: terminal partition error"))
		consumer.mu.Lock()
		consumer.storeAssignmentSnapshot()
		consumer.mu.Unlock()
		metadatatest.AssertEqualKafkaReceiverPartitionPaused(t, telemetry, []metricdata.DataPoint[int64]{{Value: 1}}, metricdatatest.IgnoreTimestamp())

		// Simulate a lost callback.
		consumer.lost(t.Context(), nil, map[string][]int32{topic: {0}}, true)
		require.False(t, partitionConsumer.paused.Load())
		_, err := telemetry.GetMetric("otelcol_kafka_receiver_partition_paused")
		require.Error(t, err, "revoked partition must not be reported")
	})
}

func TestCancelledBackoffCountsPremarkedDrop(t *testing.T) {
	const topic = "test"
	cases := []struct {
		name        string
		marking     MessageMarking
		wantDropped int64
		wantMarked  int64
	}{
		{
			name:        "sequential premarked record",
			wantDropped: 1,
			wantMarked:  1,
		},
		{
			name:       "sequential after record stays unmarked",
			marking:    MessageMarking{After: true, OnError: true},
			wantMarked: -1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			consumer, kafkaClient, partitionConsumer, telemetry := newIndependentConsumer(t, topic, 1, tc.marking, false)
			// The first delay must be shorter than max elapsed, or backoff
			// stops immediately and never reaches the cancellation wait.
			consumer.config.ErrorBackOff = configretry.BackOffConfig{
				Enabled:             true,
				InitialInterval:     time.Second,
				RandomizationFactor: 0,
				Multiplier:          1,
				MaxInterval:         time.Second,
				MaxElapsedTime:      time.Minute,
			}
			entered := make(chan struct{})
			consumer.consumeMessage = func(context.Context, *kgo.Record, attribute.Set, *partitionTelemetry) error {
				close(entered)
				return errors.New("refused")
			}

			done := make(chan partitionBatchResult, 1)
			go func() { done <- consumer.processPartitionBatch(partitionConsumer, offsetBatch(1)) }()
			select {
			case <-entered:
			case <-time.After(10 * time.Second):
				t.Fatal("record did not reach Consume")
			}
			partitionConsumer.cancelContext(errors.New("stopping processing"))

			select {
			case <-done:
			case <-time.After(10 * time.Second):
				t.Fatal("batch did not return after cancellation")
			}

			marked := kafkaClient.MarkedOffsets()[topic]
			if tc.wantMarked < 0 {
				require.Empty(t, marked)
			} else {
				require.Len(t, marked, 1)
				require.Equal(t, tc.wantMarked, marked[0].Offset)
			}
			if tc.wantDropped == 0 {
				requireNoDropped(t, telemetry)
				return
			}
			metadatatest.AssertEqualKafkaReceiverRecordsDropped(t, telemetry, []metricdata.DataPoint[int64]{{
				Value: tc.wantDropped,
			}}, metricdatatest.IgnoreTimestamp())
		})
	}
}

// requireNoDropped fails if the records dropped metric has any data point.
func requireNoDropped(t *testing.T, telemetry *componenttest.Telemetry) {
	t.Helper()
	_, err := telemetry.GetMetric("otelcol_kafka_receiver_records_dropped")
	require.Error(t, err)
}

func TestProcessPartitionBatchCancelledSkipsExtraConsume(t *testing.T) {
	consumer, _, partitionConsumer, _ := newMaxInFlightConsumer(t, 2)
	entered := make(chan struct{})
	releases := make([]chan struct{}, 2)
	for i := range releases {
		releases[i] = make(chan struct{})
	}
	var calls atomic.Int64
	consumer.consumeMessage = func(_ context.Context, record *kgo.Record, _ attribute.Set, _ *partitionTelemetry) error {
		calls.Add(1)
		if record.Offset >= 2 {
			return nil
		}
		entered <- struct{}{}
		<-releases[record.Offset]
		return nil
	}

	done := make(chan partitionBatchResult, 1)
	go func() {
		done <- consumer.processPartitionBatch(partitionConsumer, offsetBatch(3))
	}()

	timeout := time.After(10 * time.Second)
	for range 2 {
		select {
		case <-entered:
		case <-timeout:
			t.Fatal("in-flight Consume calls did not start")
		}
	}
	// The next acquire must already be waiting for room. A cancel
	// before that wait ends at the loop's context check and never enters acquire.
	waitAcquireBlocked(t)
	partitionConsumer.cancel(context.Canceled)
	close(releases[0])
	close(releases[1])

	var result partitionBatchResult
	select {
	case result = <-done:
	case <-timeout:
		t.Fatal("batch did not return")
	}
	require.False(t, result.terminal)
	require.Nil(t, result.rewindRecord)
	require.Equal(t, int64(2), calls.Load())
	require.Nil(t, partitionConsumer.skipConsume)
}

func TestProcessPartitionBatchCancelDoesNotStartNext(t *testing.T) {
	consumer, _, partitionConsumer, _ := newMaxInFlightConsumer(t, 1)
	entered := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int64
	consumer.consumeMessage = func(_ context.Context, record *kgo.Record, _ attribute.Set, _ *partitionTelemetry) error {
		calls.Add(1)
		if record.Offset == 0 {
			entered <- struct{}{}
			<-release
		}
		return nil
	}

	done := make(chan partitionBatchResult, 1)
	go func() {
		done <- consumer.processPartitionBatch(partitionConsumer, offsetBatch(2))
	}()

	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("first Consume did not start")
	}
	partitionConsumer.cancel(context.Canceled)
	close(release)

	var result partitionBatchResult
	select {
	case result = <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("batch did not return")
	}
	require.Nil(t, result.rewindRecord)
	require.Equal(t, int64(1), calls.Load())
}

// TestPartitionWindowPerFetch checks that with the default window the worker
// starts nothing from the second fetch until every call of the first finishes.
func TestPartitionWindowPerFetch(t *testing.T) {
	consumer, kafkaClient, partitionConsumer, telemetry := newMaxInFlightConsumer(t, 4)
	entered, releases, _ := blockingConsume(consumer, 4)
	mailbox := startPartitionWorker(t, consumer, partitionConsumer)
	mailbox.enqueue(offsetBatchFrom(0, 2), func(partitionPauseReason) {})
	mailbox.enqueue(offsetBatchFrom(2, 2), func(partitionPauseReason) {})

	waitEntered(t, entered, 2)
	metadatatest.AssertEqualKafkaReceiverPartitionInFlightRecords(t, telemetry, []metricdata.DataPoint[int64]{{Value: 2}}, metricdatatest.IgnoreTimestamp())
	releases[1] <- nil
	requireNoEntry(t, entered, "started a call from the second fetch before the first drained")
	releases[0] <- nil
	waitEntered(t, entered, 2)
	releases[2] <- nil
	releases[3] <- nil
	requireMarked(t, kafkaClient, 4)
}

// TestPartitionWindowSpansFetches checks that with cross_fetch calls from two
// fetches run at once, and that pc.wg, which revoke and shutdown wait on,
// covers both.
func TestPartitionWindowSpansFetches(t *testing.T) {
	consumer, kafkaClient, partitionConsumer, telemetry := newCrossFetchConsumer(t, 4)
	entered, releases, _ := blockingConsume(consumer, 4)
	mailbox := startPartitionWorker(t, consumer, partitionConsumer)
	mailbox.enqueue(offsetBatchFrom(0, 2), func(partitionPauseReason) {})
	mailbox.enqueue(offsetBatchFrom(2, 2), func(partitionPauseReason) {})

	// Two records per fetch, so four calls at once proves the window spans fetches.
	waitEntered(t, entered, 4)
	metadatatest.AssertEqualKafkaReceiverPartitionInFlightRecords(t, telemetry, []metricdata.DataPoint[int64]{{Value: 4}}, metricdatatest.IgnoreTimestamp())

	releases[0] <- nil
	requireMarked(t, kafkaClient, 1)

	partitionConsumer.cancelContext(errors.New("revoked"))
	stopped := make(chan struct{})
	go func() {
		partitionConsumer.wg.Wait()
		close(stopped)
	}()
	for _, off := range []int{1, 2} {
		requireNotClosed(t, stopped, "pc.wg returned while a call was in Consume")
		releases[off] <- context.Canceled
	}
	requireNotClosed(t, stopped, "pc.wg returned while a call from the second fetch was in Consume")
	releases[3] <- context.Canceled
	select {
	case <-stopped:
	case <-time.After(10 * time.Second):
		t.Fatal("pc.wg did not return after every call finished")
	}
	requireMarked(t, kafkaClient, 1)
}

// TestPartitionWindowPrefixAcrossFetches checks that the mark moves across a
// fetch boundary when calls finish out of order.
func TestPartitionWindowPrefixAcrossFetches(t *testing.T) {
	const topic = "test"
	consumer, kafkaClient, partitionConsumer, _ := newCrossFetchConsumer(t, 4)
	entered, releases, _ := blockingConsume(consumer, 4)

	second := offsetBatchFrom(2, 2)
	second.HighWatermark = 10
	// Both calls are blocked, so the worker has started records from both fetches.
	consumer.processPartitionBatch(partitionConsumer, offsetBatchFrom(0, 2))
	consumer.processPartitionBatch(partitionConsumer, second)
	waitEntered(t, entered, 4)

	releases[2] <- nil
	time.Sleep(50 * time.Millisecond)
	require.Empty(t, kafkaClient.MarkedOffsets()[topic], "marked past an unfinished record")
	releases[0] <- nil
	requireMarked(t, kafkaClient, 1)
	releases[1] <- nil
	requireMarked(t, kafkaClient, 3)
	releases[3] <- nil
	requireMarked(t, kafkaClient, 4)
	require.Eventually(t, func() bool { return partitionConsumer.offsetLag.Load() == 6 },
		10*time.Second, time.Millisecond, "lag must use the high watermark of the marked record's fetch")
	partitionConsumer.window.wg.Wait()
}

// TestMarkedOffsetGauge verifies kafka_receiver_marked_offset tracks contiguous
// mark progress across sequential, message_marking.after=false, cross_fetch,
// rewind, backpressure pause, and terminal pause paths.
func TestMarkedOffsetGauge(t *testing.T) {
	t.Run("advances on mark not dispatch", func(t *testing.T) {
		consumer, kafkaClient, partitionConsumer, telemetry := newMaxInFlightConsumer(t, 1)
		t.Cleanup(consumer.telemetryBuilder.Shutdown)
		entered, releases, _ := blockingConsume(consumer, 2)

		runBatch := func(batch kgo.FetchTopicPartition) <-chan struct{} {
			done := make(chan struct{})
			go func() {
				defer close(done)
				consumer.processPartitionBatch(partitionConsumer, batch)
			}()
			return done
		}

		// Record 0 is dispatched and blocked before marking: gauge must stay unreported.
		done0 := runBatch(offsetBatchFrom(0, 1))
		waitEntered(t, entered, 1)
		_, err := telemetry.GetMetric("otelcol_kafka_receiver_marked_offset")
		require.Error(t, err, "marked offset must not report before the first record is marked")
		require.Empty(t, kafkaClient.MarkedOffsets()["test"])

		releases[0] <- nil
		<-done0
		metadatatest.AssertEqualKafkaReceiverCurrentOffset(t, telemetry, []metricdata.DataPoint[int64]{{Value: 0}}, metricdatatest.IgnoreTimestamp())
		requireSingleMarkedOffset(t, telemetry, kafkaClient, 0)

		// Record 1 is dispatched and blocked: current_offset advances to 1 while marked_offset stays at 0.
		done1 := runBatch(offsetBatchFrom(1, 1))
		waitEntered(t, entered, 1)
		metadatatest.AssertEqualKafkaReceiverCurrentOffset(t, telemetry, []metricdata.DataPoint[int64]{{Value: 1}}, metricdatatest.IgnoreTimestamp())
		requireSingleMarkedOffset(t, telemetry, kafkaClient, 0)

		releases[1] <- nil
		<-done1
		requireSingleMarkedOffset(t, telemetry, kafkaClient, 1)
	})

	t.Run("message_marking.after false advances on dispatch", func(t *testing.T) {
		consumer, kafkaClient, partitionConsumer, telemetry := newMaxInFlightConsumer(t, 1)
		consumer.config.MessageMarking.After = false
		consumer.config.ErrorBackOff.Enabled = false
		t.Cleanup(consumer.telemetryBuilder.Shutdown)
		entered, releases, _ := blockingConsume(consumer, 2)

		runBatch := func(batch kgo.FetchTopicPartition) <-chan partitionBatchResult {
			done := make(chan partitionBatchResult, 1)
			go func() {
				done <- consumer.processPartitionBatch(partitionConsumer, batch)
			}()
			return done
		}

		// Record 0 is marked immediately on dispatch while Consume is blocked.
		done0 := runBatch(offsetBatchFrom(0, 1))
		waitEntered(t, entered, 1)
		require.Equal(t, int64(0), partitionConsumer.currentOffset.Load())
		requireSingleMarkedOffset(t, telemetry, kafkaClient, 0)
		releases[0] <- nil
		require.Nil(t, (<-done0).rewindRecord)

		// Record 1 advances both gauges on dispatch even when Consume later fails.
		done1 := runBatch(offsetBatchFrom(1, 1))
		waitEntered(t, entered, 1)
		metadatatest.AssertEqualKafkaReceiverCurrentOffset(t, telemetry, []metricdata.DataPoint[int64]{{Value: 1}}, metricdatatest.IgnoreTimestamp())
		requireSingleMarkedOffset(t, telemetry, kafkaClient, 1)
		releases[1] <- errors.New("transient error")
		res1 := <-done1
		require.False(t, res1.terminal)
		require.Nil(t, res1.rewindRecord)
		requireSingleMarkedOffset(t, telemetry, kafkaClient, 1)
	})

	t.Run("cross_fetch stays frozen on stall then jumps across contiguous range", func(t *testing.T) {
		consumer, kafkaClient, partitionConsumer, telemetry := newCrossFetchConsumer(t, 6)
		t.Cleanup(consumer.telemetryBuilder.Shutdown)
		entered, releases, _ := blockingConsume(consumer, 6)

		// First record (0) stalls while records 1 and 2 are dispatched and complete out of order.
		// Before any record is marked, marked_offset reports firstRecord.Offset - 1 (-1 at offset 0)
		// so current_offset - marked_offset still detects the stall.
		consumer.processPartitionBatch(partitionConsumer, offsetBatchFrom(0, 2))
		consumer.processPartitionBatch(partitionConsumer, offsetBatchFrom(2, 1))
		waitEntered(t, entered, 3)

		releases[1] <- nil
		releases[2] <- nil
		waitWindowInFlight(t, partitionConsumer, 1)
		metadatatest.AssertEqualKafkaReceiverCurrentOffset(t, telemetry, []metricdata.DataPoint[int64]{{Value: 2}}, metricdatatest.IgnoreTimestamp())
		metadatatest.AssertEqualKafkaReceiverMarkedOffset(t, telemetry, []metricdata.DataPoint[int64]{{Value: -1}}, metricdatatest.IgnoreTimestamp())
		require.Empty(t, kafkaClient.MarkedOffsets()["test"])

		// Completing record 0 marks the entire contiguous prefix 0..2 at once.
		releases[0] <- nil
		waitWindowInFlight(t, partitionConsumer, 0)
		requireSingleMarkedOffset(t, telemetry, kafkaClient, 2)

		// Record 3 stalls while records 4 and 5 are dispatched and complete out of order.
		consumer.processPartitionBatch(partitionConsumer, offsetBatchFrom(3, 2))
		consumer.processPartitionBatch(partitionConsumer, offsetBatchFrom(5, 1))
		waitEntered(t, entered, 3)

		releases[4] <- nil
		releases[5] <- nil
		waitWindowInFlight(t, partitionConsumer, 1)
		metadatatest.AssertEqualKafkaReceiverCurrentOffset(t, telemetry, []metricdata.DataPoint[int64]{{Value: 5}}, metricdatatest.IgnoreTimestamp())
		requireSingleMarkedOffset(t, telemetry, kafkaClient, 2)

		// Completing record 3 jumps marked_offset across the contiguous range 3..5.
		releases[3] <- nil
		waitWindowInFlight(t, partitionConsumer, 0)
		partitionConsumer.window.wg.Wait()
		requireSingleMarkedOffset(t, telemetry, kafkaClient, 5)
	})

	t.Run("cross_fetch transient rewind keeps marked_offset frozen during pause then advances on replay", func(t *testing.T) {
		consumer, kafkaClient, partitionConsumer, telemetry := newCrossFetchConsumer(t, 4)
		t.Cleanup(consumer.telemetryBuilder.Shutdown)
		consumer.config.MessageMarking.OnError = false
		entered, releases, calls := blockingConsume(consumer, 3)

		mailbox := startPartitionWorker(t, consumer, partitionConsumer)
		t.Cleanup(func() {
			partitionConsumer.cancelContext(nil)
			partitionConsumer.wg.Wait()
		})

		require.True(t, mailbox.enqueue(offsetBatchFrom(0, 1), func(partitionPauseReason) {}))
		waitEntered(t, entered, 1)
		releases[0] <- nil
		require.EventuallyWithT(t, func(ct *assert.CollectT) {
			assertSingleMarkedOffset(ct, telemetry, kafkaClient, 0)
		}, 5*time.Second, time.Millisecond)

		require.True(t, mailbox.enqueue(offsetBatchFrom(1, 1), func(partitionPauseReason) {}))
		require.True(t, mailbox.enqueue(offsetBatchFrom(2, 1), func(partitionPauseReason) {}))
		waitEntered(t, entered, 2)
		releases[2] <- nil
		waitWindowInFlight(t, partitionConsumer, 1)

		releases[1] <- errors.New("transient failure")
		var control partitionControl
		select {
		case control = <-consumer.controls:
		case <-time.After(10 * time.Second):
			t.Fatal("worker did not request a rewind")
		}

		// Rewind pause keeps reporting 0 (never regresses, never skips 1, never suppresses gauge).
		require.NotZero(t, partitionConsumer.pauseReasons.Load()&uint32(partitionPauseRewind))
		requireSingleMarkedOffset(t, telemetry, kafkaClient, 0)
		metadatatest.AssertEqualKafkaReceiverPartitionPaused(t, telemetry, []metricdata.DataPoint[int64]{{Value: 0}}, metricdatatest.IgnoreTimestamp())

		require.Equal(t, int64(1), mailbox.takeOffsetChange().Offset)
		control.applied <- true

		require.True(t, mailbox.enqueue(offsetBatchFrom(1, 2), func(partitionPauseReason) {}))
		waitEntered(t, entered, 1)
		requireSingleMarkedOffset(t, telemetry, kafkaClient, 0)

		releases[1] <- nil
		require.EventuallyWithT(t, func(ct *assert.CollectT) {
			assertSingleMarkedOffset(ct, telemetry, kafkaClient, 2)
		}, 5*time.Second, time.Millisecond)
		require.Equal(t, int64(2), calls[1].Load())
		require.Equal(t, int64(1), calls[2].Load())
	})

	t.Run("cross_fetch temporary backpressure pause keeps reporting last marked_offset", func(t *testing.T) {
		const recordSize = 10
		consumer, kafkaClient, partitionConsumer, telemetry := newCrossFetchConsumer(t, 8)
		t.Cleanup(consumer.telemetryBuilder.Shutdown)
		consumer.config.PartitionProcessing.MaxInFlight.Bytes = 3 * (recordSize + recordOverhead)
		entered, releases, _ := blockingConsume(consumer, 6)

		partitionConsumer.mailbox = newPartitionMailbox(partitionConsumer.ctx, 1, 0)
		partitionConsumer.mailbox.telemetry = partitionConsumer.telemetry
		require.True(t, partitionConsumer.add())
		go consumer.runPartitionWorker(partitionConsumer, topicPartition{topic: "test", partition: 0})
		t.Cleanup(func() {
			partitionConsumer.cancelContext(nil)
			partitionConsumer.wg.Wait()
		})

		sizedBatch := func(start, n int) kgo.FetchTopicPartition {
			b := offsetBatchFrom(start, n)
			for _, r := range b.Records {
				r.Value = make([]byte, recordSize)
			}
			return b
		}
		pauseFn := func(reason partitionPauseReason) {
			partitionConsumer.addPauseReason(reason)
			kafkaClient.PauseFetchPartitions(map[string][]int32{"test": {0}})
		}

		require.True(t, partitionConsumer.mailbox.enqueue(sizedBatch(0, 1), pauseFn))
		waitEntered(t, entered, 1)
		releases[0] <- nil
		require.EventuallyWithT(t, func(ct *assert.CollectT) {
			assertSingleMarkedOffset(ct, telemetry, kafkaClient, 0)
		}, 5*time.Second, time.Millisecond)

		require.True(t, partitionConsumer.mailbox.enqueue(sizedBatch(1, 4), pauseFn))
		waitEntered(t, entered, 3)
		waitAcquireBlocked(t)
		releases[2] <- nil
		releases[3] <- nil
		waitWindowInFlight(t, partitionConsumer, 1)

		// Backpressure pause keeps reporting 0 (unlike terminal pause).
		require.True(t, partitionConsumer.mailbox.enqueue(sizedBatch(5, 1), pauseFn))
		require.Equal(t, uint32(partitionPauseBackpressure), partitionConsumer.pauseReasons.Load())
		requireSingleMarkedOffset(t, telemetry, kafkaClient, 0)
		metadatatest.AssertEqualKafkaReceiverPartitionPaused(t, telemetry, []metricdata.DataPoint[int64]{{Value: 0}}, metricdatatest.IgnoreTimestamp())

		releases[1] <- nil
		waitEntered(t, entered, 2)
		releases[4] <- nil
		releases[5] <- nil
		require.EventuallyWithT(t, func(ct *assert.CollectT) {
			assertSingleMarkedOffset(ct, telemetry, kafkaClient, 5)
		}, 5*time.Second, time.Millisecond)
	})

	t.Run("partial batch terminal pause marks accepted prefix and suppresses gauge", func(t *testing.T) {
		consumer, kafkaClient, partitionConsumer, telemetry := newMaxInFlightConsumer(t, 1)
		t.Cleanup(consumer.telemetryBuilder.Shutdown)
		consumer.consumeMessage = func(_ context.Context, r *kgo.Record, _ attribute.Set, _ *partitionTelemetry) error {
			if r.Offset == 1 {
				return consumererror.NewPermanent(errors.New("permanent failure"))
			}
			return nil
		}

		result := consumer.processPartitionBatch(partitionConsumer, offsetBatchFrom(0, 2))
		require.True(t, result.terminal)
		requireMarked(t, kafkaClient, 1)
		require.False(t, partitionConsumer.markedOffsetReportable.Load())
		_, err := telemetry.GetMetric("otelcol_kafka_receiver_marked_offset")
		require.Error(t, err, "marked offset must stay suppressed after terminal pause in partial batch")
	})

	t.Run("first record stall after restart seeds marked_offset across multiple cross_fetch batches", func(t *testing.T) {
		consumer, kafkaClient, partitionConsumer, telemetry := newCrossFetchConsumer(t, 6)
		t.Cleanup(consumer.telemetryBuilder.Shutdown)
		entered, releases, _ := blockingConsume(consumer, 9)

		// Assignment resumes at offset 5; record 5 stalls while records 6..8 span two fetches.
		consumer.processPartitionBatch(partitionConsumer, offsetBatchFrom(5, 2))
		consumer.processPartitionBatch(partitionConsumer, offsetBatchFrom(7, 2))
		waitEntered(t, entered, 4)

		releases[6] <- nil
		releases[7] <- nil
		releases[8] <- nil
		waitWindowInFlight(t, partitionConsumer, 1)

		// marked_offset stays at 4 (firstRecord.Offset - 1) and is not overwritten by batch 2.
		metadatatest.AssertEqualKafkaReceiverCurrentOffset(t, telemetry, []metricdata.DataPoint[int64]{{Value: 8}}, metricdatatest.IgnoreTimestamp())
		metadatatest.AssertEqualKafkaReceiverMarkedOffset(t, telemetry, []metricdata.DataPoint[int64]{{Value: 4}}, metricdatatest.IgnoreTimestamp())
		require.Empty(t, kafkaClient.MarkedOffsets()["test"])

		// Completing record 5 jumps marked_offset to 8.
		releases[5] <- nil
		waitWindowInFlight(t, partitionConsumer, 0)
		partitionConsumer.window.wg.Wait()
		requireSingleMarkedOffset(t, telemetry, kafkaClient, 8)
	})

	t.Run("first record transient rewind reports seeded marked_offset then advances on replay", func(t *testing.T) {
		consumer, kafkaClient, partitionConsumer, telemetry := newMaxInFlightConsumer(t, 1)
		t.Cleanup(consumer.telemetryBuilder.Shutdown)
		consumer.config.MessageMarking.OnError = false

		failFirst := true
		consumer.consumeMessage = func(_ context.Context, _ *kgo.Record, _ attribute.Set, _ *partitionTelemetry) error {
			if failFirst {
				failFirst = false
				return errors.New("transient failure")
			}
			return nil
		}

		res := consumer.processPartitionBatch(partitionConsumer, offsetBatchFrom(5, 2))
		require.NotNil(t, res.rewindRecord)
		require.Equal(t, int64(5), res.rewindRecord.Offset)
		metadatatest.AssertEqualKafkaReceiverCurrentOffset(t, telemetry, []metricdata.DataPoint[int64]{{Value: 5}}, metricdatatest.IgnoreTimestamp())
		metadatatest.AssertEqualKafkaReceiverMarkedOffset(t, telemetry, []metricdata.DataPoint[int64]{{Value: 4}}, metricdatatest.IgnoreTimestamp())
		require.Empty(t, kafkaClient.MarkedOffsets()["test"])

		res = consumer.processPartitionBatch(partitionConsumer, offsetBatchFrom(5, 2))
		require.Nil(t, res.rewindRecord)
		requireSingleMarkedOffset(t, telemetry, kafkaClient, 6)
	})

	t.Run("first record terminal pause stays suppressed despite seeding", func(t *testing.T) {
		consumer, kafkaClient, partitionConsumer, telemetry := newMaxInFlightConsumer(t, 1)
		t.Cleanup(consumer.telemetryBuilder.Shutdown)
		consumer.consumeMessage = func(_ context.Context, _ *kgo.Record, _ attribute.Set, _ *partitionTelemetry) error {
			return consumererror.NewPermanent(errors.New("permanent failure"))
		}

		result := consumer.processPartitionBatch(partitionConsumer, offsetBatchFrom(5, 2))
		require.True(t, result.terminal)
		require.Empty(t, kafkaClient.MarkedOffsets()["test"])
		require.False(t, partitionConsumer.markedOffsetReportable.Load())
		_, err := telemetry.GetMetric("otelcol_kafka_receiver_marked_offset")
		require.Error(t, err, "marked offset must stay suppressed on terminal pause of first record")
	})
}

// TestPartitionWindowFailureWakesIdleWorker checks that a failure wakes a
// worker with an empty mailbox, so it rewinds without waiting for a new fetch.
func TestPartitionWindowFailureWakesIdleWorker(t *testing.T) {
	consumer, kafkaClient, partitionConsumer, _ := newCrossFetchConsumer(t, 4)
	entered, releases, calls := blockingConsume(consumer, 2)
	mailbox := startPartitionWorker(t, consumer, partitionConsumer)
	mailbox.enqueue(offsetBatchFrom(0, 2), func(partitionPauseReason) {})
	waitEntered(t, entered, 2)
	// The mailbox is empty, so only the failure can wake the worker.
	releases[1] <- nil
	releases[0] <- errors.New("boom")

	var control partitionControl
	select {
	case control = <-consumer.controls:
	case <-time.After(10 * time.Second):
		t.Fatal("worker did not request a rewind")
	}
	require.Equal(t, int64(0), mailbox.takeOffsetChange().Offset)
	control.applied <- true

	mailbox.enqueue(offsetBatchFrom(0, 2), func(partitionPauseReason) {})
	waitEntered(t, entered, 1)
	releases[0] <- nil
	requireMarked(t, kafkaClient, 2)
	require.Equal(t, int64(2), calls[0].Load())
	require.Equal(t, int64(1), calls[1].Load(), "the re-fetch must skip the finished record")
}

// TestPartitionWindowFailureWakesIdleWorkerPause checks that a failure without
// backoff wakes an idle worker, which then pauses the partition it owns and
// exits without marking past the failed record.
func TestPartitionWindowFailureWakesIdleWorkerPause(t *testing.T) {
	const topic = "test"
	consumer, kafkaClient, partitionConsumer, _ := newIndependentConsumer(t, topic, 4, MessageMarking{After: true}, false)
	consumer.config.PartitionProcessing.MaxInFlight.Window = InFlightWindowCrossFetch
	consumer.config.PartitionProcessing.MaxInFlight.Bytes = 1 << 20
	entered, releases, _ := blockingConsume(consumer, 2)
	mailbox := startPartitionWorker(t, consumer, partitionConsumer)
	require.True(t, mailbox.enqueue(offsetBatchFrom(0, 2), func(partitionPauseReason) {}))
	waitEntered(t, entered, 2)
	// The mailbox is empty, so only the failure can wake the worker.
	releases[1] <- nil
	releases[0] <- errors.New("boom")

	workerDone := make(chan struct{})
	go func() {
		partitionConsumer.wg.Wait()
		close(workerDone)
	}()
	select {
	case <-workerDone:
	case <-time.After(10 * time.Second):
		t.Fatal("worker did not exit after the failure")
	}
	require.Contains(t, kafkaClient.PauseFetchPartitions(nil)[topic], int32(0))
	require.Error(t, partitionConsumer.ctx.Err())
	require.Empty(t, kafkaClient.MarkedOffsets()[topic])
}

// TestPartitionWindowSkipAcrossFetches checks that after a failure a later
// fetch starts nothing and waits for the calls still running. Records that
// finished above the failed one are then skipped on the replay, whichever fetch
// they came from.
func TestPartitionWindowSkipAcrossFetches(t *testing.T) {
	const topic = "test"
	consumer, kafkaClient, partitionConsumer, _ := newCrossFetchConsumer(t, 4)
	entered, releases, calls := blockingConsume(consumer, 6)
	consumer.processPartitionBatch(partitionConsumer, offsetBatchFrom(0, 2))
	consumer.processPartitionBatch(partitionConsumer, offsetBatchFrom(2, 2))
	waitEntered(t, entered, 4)
	releases[2] <- nil
	releases[3] <- nil
	releases[0] <- errors.New("boom")
	require.Eventually(t, partitionConsumer.window.hasFailed, 10*time.Second, time.Millisecond)

	// Offset 1 is still in Consume, so the later fetch must wait for it.
	done := make(chan partitionBatchResult, 1)
	go func() { done <- consumer.processPartitionBatch(partitionConsumer, offsetBatchFrom(4, 2)) }()
	select {
	case off := <-entered:
		t.Fatalf("started offset %d from a later fetch after a failure", off)
	case <-done:
		t.Fatal("returned while offset 1 was still in Consume")
	case <-time.After(50 * time.Millisecond):
	}
	releases[1] <- nil
	result := <-done
	require.NotNil(t, result.rewindRecord)
	require.Equal(t, int64(0), result.rewindRecord.Offset)
	require.Equal(t, map[int64]bool{1: false, 2: false, 3: false}, partitionConsumer.skipConsume)
	require.Empty(t, kafkaClient.MarkedOffsets()[topic])

	done = make(chan partitionBatchResult, 1)
	go func() { done <- consumer.processPartitionBatch(partitionConsumer, offsetBatch(4)) }()
	waitEntered(t, entered, 1)
	requireNoEntry(t, entered, "the re-fetch called Consume for a finished record")
	releases[0] <- nil
	require.Nil(t, (<-done).rewindRecord)
	require.Equal(t, int64(2), calls[0].Load())
	for off := 1; off < 4; off++ {
		require.Equal(t, int64(1), calls[off].Load())
	}
	require.Zero(t, calls[4].Load())
	require.Zero(t, calls[5].Load())
	requireMarked(t, kafkaClient, 4)
	// The worker trims the skip set on its next fetch, once the mark has moved.
	empty := kgo.FetchTopicPartition{Topic: topic, FetchPartition: kgo.FetchPartition{Partition: 0}}
	consumer.processPartitionBatch(partitionConsumer, empty)
	require.Nil(t, partitionConsumer.skipConsume)
}

// windowModes runs a test in both windows. cross_fetch splits the three
// records over two fetches, so the window carries its state across the fetch
// boundary. per_fetch keeps them in one fetch, since it would otherwise wait
// for the first fetch to drain.
var windowModes = []struct {
	name string
	new  func(testing.TB, int) (*franzConsumer, *kgo.Client, *pc, *componenttest.Telemetry)
	// fetchSizes is the number of records in each fetch.
	fetchSizes []int
}{
	{name: "per_fetch", new: newMaxInFlightConsumer, fetchSizes: []int{3}},
	{name: "cross_fetch", new: newCrossFetchConsumer, fetchSizes: []int{2, 1}},
}

// sizedFetches builds fetches of the given sizes with consecutive offsets from
// 0. Each record has size value bytes.
func sizedFetches(fetchSizes []int, size int) []kgo.FetchTopicPartition {
	fetches := make([]kgo.FetchTopicPartition, 0, len(fetchSizes))
	start := 0
	for _, n := range fetchSizes {
		fetch := offsetBatchFrom(start, n)
		for _, r := range fetch.Records {
			r.Value = make([]byte, size)
		}
		fetches = append(fetches, fetch)
		start += n
	}
	return fetches
}

// TestPartitionWindowHoldsBytesUntilMark checks that a records slot frees when
// the call returns, but the bytes only free once the mark passes the record. A
// slow first record then limits how many finished bytes pile up behind it, not
// how many calls run.
func TestPartitionWindowHoldsBytesUntilMark(t *testing.T) {
	const recordSize = 10
	limits := []struct {
		name    string
		records int
		bytes   int
		// startsAtFinish is whether offset 2 starts once offset 1 finishes while
		// offset 0 is still running.
		startsAtFinish bool
	}{
		{name: "records", records: 2, startsAtFinish: true},
		{name: "bytes", records: 8, bytes: 2 * (recordSize + recordOverhead)},
	}
	for _, mode := range windowModes {
		for _, limit := range limits {
			t.Run(mode.name+"/"+limit.name, func(t *testing.T) {
				consumer, kafkaClient, partitionConsumer, telemetry := mode.new(t, limit.records)
				if limit.bytes > 0 {
					consumer.config.PartitionProcessing.MaxInFlight.Bytes = limit.bytes
				}
				entered, releases, _ := blockingConsume(consumer, 3)
				mailbox := startPartitionWorker(t, consumer, partitionConsumer)
				for _, fetch := range sizedFetches(mode.fetchSizes, recordSize) {
					mailbox.enqueue(fetch, func(partitionPauseReason) {})
				}

				waitEntered(t, entered, 2)
				releases[1] <- nil
				if limit.startsAtFinish {
					waitEntered(t, entered, 1)
					metadatatest.AssertEqualKafkaReceiverPartitionInFlightRecords(t, telemetry, []metricdata.DataPoint[int64]{{Value: 2}}, metricdatatest.IgnoreTimestamp())
				} else {
					requireNoEntry(t, entered, "started a call in the bytes of a finished record the mark has not passed")
				}
				releases[0] <- nil
				if !limit.startsAtFinish {
					waitEntered(t, entered, 1)
				}
				releases[2] <- nil
				requireMarked(t, kafkaClient, 3)
			})
		}
	}
}

// TestPartitionWindowFailureWakesAcquire checks that a worker waiting in
// acquire stops when the first record in the window fails. The failure doesn't
// move the mark, so only the call returning can wake the worker. The replay
// after the rewind then runs under the same cap, and the record it skips holds
// its bytes until the mark passes it.
func TestPartitionWindowFailureWakesAcquire(t *testing.T) {
	const recordSize = 10
	for _, mode := range windowModes {
		t.Run(mode.name, func(t *testing.T) {
			consumer, _, partitionConsumer, _ := mode.new(t, 8)
			consumer.config.PartitionProcessing.MaxInFlight.Bytes = 2 * (recordSize + recordOverhead)
			entered, releases, _ := blockingConsume(consumer, 3)
			fetches := sizedFetches(mode.fetchSizes, recordSize)
			last := len(fetches) - 1
			// cross_fetch returns once a fetch's records have started, so only the
			// last fetch blocks, in acquire for offset 2.
			for _, fetch := range fetches[:last] {
				require.Nil(t, consumer.processPartitionBatch(partitionConsumer, fetch).rewindRecord)
			}
			done := make(chan partitionBatchResult, 1)
			go func() { done <- consumer.processPartitionBatch(partitionConsumer, fetches[last]) }()

			waitEntered(t, entered, 2)
			waitAcquireBlocked(t)
			releases[0] <- errors.New("consume failed")
			releases[1] <- nil
			select {
			case result := <-done:
				require.NotNil(t, result.rewindRecord)
				require.Equal(t, int64(0), result.rewindRecord.Offset)
			case <-time.After(10 * time.Second):
				t.Fatal("the worker stayed blocked in acquire after a record failed")
			}
			requireNoEntry(t, entered, "started a call after a record failed")

			// The failed window gave all its bytes back. Offset 1 already finished
			// and is skipped, but its bytes still count, so offset 2 waits for the
			// mark to pass offsets 0 and 1.
			replay := make(chan partitionBatchResult, 1)
			go func() {
				replay <- consumer.processPartitionBatch(partitionConsumer, sizedFetches([]int{3}, recordSize)[0])
			}()
			waitEntered(t, entered, 1)
			releases[0] <- nil
			waitEntered(t, entered, 1)
			releases[2] <- nil
			require.Nil(t, (<-replay).rewindRecord)
			partitionConsumer.window.wg.Wait()
		})
	}
}

// TestPartitionWindowCapAcrossFetches checks that records and bytes limit the
// whole window, so a slot freed by the first fetch goes to the second.
func TestPartitionWindowCapAcrossFetches(t *testing.T) {
	const (
		topic      = "test"
		recordSize = 10
	)
	cases := []struct {
		name    string
		records int
		bytes   int
	}{
		{name: "records", records: 3},
		{name: "bytes", records: 8, bytes: 3 * (recordSize + recordOverhead)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			consumer, kafkaClient, partitionConsumer, _ := newCrossFetchConsumer(t, tc.records)
			if tc.bytes > 0 {
				consumer.config.PartitionProcessing.MaxInFlight.Bytes = tc.bytes
			}
			entered, releases, _ := blockingConsume(consumer, 6)
			mailbox := startPartitionWorker(t, consumer, partitionConsumer)
			for start := 0; start < 6; start += 2 {
				batch := offsetBatchFrom(start, 2)
				for _, r := range batch.Records {
					r.Key = make([]byte, recordSize/2)
					r.Value = make([]byte, recordSize/2)
				}
				mailbox.enqueue(batch, func(partitionPauseReason) {})
			}

			waitEntered(t, entered, 3)
			releases[0] <- nil
			select {
			case off := <-entered:
				require.Equal(t, int64(3), off, "the freed slot must go to the next record in the second fetch")
			case <-time.After(10 * time.Second):
				t.Fatal("no call started after a slot freed")
			}
			requireNoEntry(t, entered, "started more calls than the cap allows")
			for off := 1; off < 6; off++ {
				releases[off] <- nil
			}
			requireMarked(t, kafkaClient, 6)
		})
	}
}

// TestPartitionWindowBytesBoundEmptyRecords checks that empty records still
// count against bytes, so finished ones can't pile up without limit behind a
// slow first record. cross_fetch spreads the held records over several fetches.
func TestPartitionWindowBytesBoundEmptyRecords(t *testing.T) {
	const n = 10
	modes := []struct {
		name       string
		new        func(testing.TB, int) (*franzConsumer, *kgo.Client, *pc, *componenttest.Telemetry)
		fetchSizes []int
	}{
		{name: "per_fetch", new: newMaxInFlightConsumer, fetchSizes: []int{n}},
		{name: "cross_fetch", new: newCrossFetchConsumer, fetchSizes: []int{1, 2, n - 3}},
	}
	for _, mode := range modes {
		t.Run(mode.name, func(t *testing.T) {
			consumer, kafkaClient, partitionConsumer, _ := mode.new(t, 2)
			consumer.config.PartitionProcessing.MaxInFlight.Bytes = 3 * recordOverhead
			entered, releases, calls := blockingConsume(consumer, n)
			for off := 1; off < n; off++ {
				releases[off] <- nil
			}
			mailbox := startPartitionWorker(t, consumer, partitionConsumer)
			for _, fetch := range sizedFetches(mode.fetchSizes, 0) {
				require.True(t, mailbox.enqueue(fetch, func(partitionPauseReason) {}))
			}

			// Offset 0 blocks, while 1 and 2 finish and hold their overhead until
			// the mark passes them. That fills bytes, so offset 3 can't start even
			// though a records slot is free.
			waitEntered(t, entered, 3)
			for off := range n {
				want := int64(0)
				if off < 3 {
					want = 1
				}
				require.Equal(t, want, calls[off].Load(), "offset %d before the mark moves", off)
			}
			releases[0] <- nil
			waitEntered(t, entered, n-3)
			requireMarked(t, kafkaClient, n)
			for off := range n {
				require.Equal(t, int64(1), calls[off].Load(), "offset %d", off)
			}
		})
	}
}

func TestInflightSizeCountsHeaders(t *testing.T) {
	rec := &kgo.Record{
		Key:     make([]byte, 2),
		Value:   make([]byte, 3),
		Headers: []kgo.RecordHeader{{Key: "ab", Value: make([]byte, 4)}, {Key: "c"}},
	}
	require.Equal(t, recordOverhead+5+2*headerOverhead+7, inflightSize(rec))
	require.Equal(t, recordOverhead, inflightSize(&kgo.Record{}))
}

// blockingConsume makes Consume report each offset on entered, then return the
// error sent on releases[offset]. calls counts calls per offset.
func blockingConsume(consumer *franzConsumer, n int) (entered chan int64, releases []chan error, calls []atomic.Int64) {
	entered = make(chan int64, 2*n)
	releases = make([]chan error, n)
	for i := range releases {
		releases[i] = make(chan error, 1)
	}
	calls = make([]atomic.Int64, n)
	consumer.consumeMessage = func(_ context.Context, record *kgo.Record, _ attribute.Set, _ *partitionTelemetry) error {
		calls[record.Offset].Add(1)
		entered <- record.Offset
		return <-releases[record.Offset]
	}
	return entered, releases, calls
}

// startPartitionWorker runs the real worker loop for partition 0.
func startPartitionWorker(t *testing.T, consumer *franzConsumer, partitionConsumer *pc) *partitionMailbox {
	t.Helper()
	partitionConsumer.mailbox = newPartitionMailbox(partitionConsumer.ctx, 4, 0)
	partitionConsumer.mailbox.telemetry = partitionConsumer.telemetry
	require.True(t, partitionConsumer.add())
	go consumer.runPartitionWorker(partitionConsumer, topicPartition{topic: "test", partition: 0})
	return partitionConsumer.mailbox
}

// waitEntered waits for n Consume calls to start, then checks no more start.
func waitEntered(t *testing.T, entered <-chan int64, n int) {
	t.Helper()
	timeout := time.After(10 * time.Second)
	for range n {
		select {
		case <-entered:
		case <-timeout:
			t.Fatalf("fewer than %d Consume calls started", n)
		}
	}
	select {
	case off := <-entered:
		t.Fatalf("unexpected Consume call for offset %d", off)
	case <-time.After(50 * time.Millisecond):
	}
}

// requireMarked waits until the marked commit offset of partition 0 is want.
func requireMarked(t *testing.T, kafkaClient *kgo.Client, want int64) {
	t.Helper()
	require.Eventually(t, func() bool {
		marked := kafkaClient.MarkedOffsets()["test"]
		return len(marked) == 1 && marked[0].Offset == want
	}, 10*time.Second, time.Millisecond, "marked offset did not reach %d", want)
}

func waitWindowInFlight(t *testing.T, partitionConsumer *pc, want int) {
	t.Helper()
	require.Eventually(t, func() bool {
		partitionConsumer.window.mu.Lock()
		defer partitionConsumer.window.mu.Unlock()
		return partitionConsumer.window.inflight == want
	}, 10*time.Second, time.Millisecond, "window inflight did not reach %d", want)
}

func requireSingleMarkedOffset(t *testing.T, telemetry *componenttest.Telemetry, kafkaClient *kgo.Client, want int64) {
	t.Helper()
	metadatatest.AssertEqualKafkaReceiverMarkedOffset(t, telemetry, []metricdata.DataPoint[int64]{{Value: want}}, metricdatatest.IgnoreTimestamp())
	marked := kafkaClient.MarkedOffsets()["test"]
	off, ok := marked[0]
	require.True(t, ok, "missing franz-go marked offset for test[0]")
	require.Equal(t, want+1, off.Offset, "franz-go marked offset mismatch for test[0]")
}

func assertSingleMarkedOffset(t assert.TestingT, telemetry *componenttest.Telemetry, kafkaClient *kgo.Client, want int64) {
	got, err := telemetry.GetMetric("otelcol_kafka_receiver_marked_offset")
	if !assert.NoError(t, err) {
		return
	}
	gauge, ok := got.Data.(metricdata.Gauge[int64])
	if !assert.True(t, ok) || !assert.Len(t, gauge.DataPoints, 1) {
		return
	}
	assert.Equal(t, want, gauge.DataPoints[0].Value)
	off, ok := kafkaClient.MarkedOffsets()["test"][0]
	if assert.True(t, ok, "missing franz-go marked offset for test[0]") {
		assert.Equal(t, want+1, off.Offset, "franz-go marked offset mismatch for test[0]")
	}
}

// requireNotClosed fails if ch closes within a short wait.
func requireNotClosed(t *testing.T, ch <-chan struct{}, msg string) {
	t.Helper()
	select {
	case <-ch:
		t.Fatal(msg)
	case <-time.After(50 * time.Millisecond):
	}
}

// waitAcquireBlocked returns once a goroutine is blocked in inflightWindow.acquire.
func waitAcquireBlocked(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	buf := make([]byte, 64<<10)
	for time.Now().Before(deadline) {
		for {
			n := runtime.Stack(buf, true)
			if n < len(buf) {
				if bytes.Contains(buf[:n], []byte("inflightWindow).acquire")) {
					return
				}
				break
			}
			buf = make([]byte, len(buf)*2)
		}
		runtime.Gosched()
	}
	t.Fatal("timed out waiting for acquire to block")
}

// requireNoEntry fails if a Consume call arrives within a short wait.
func requireNoEntry[T any](t *testing.T, entered <-chan T, msg string) {
	t.Helper()
	select {
	case <-entered:
		t.Fatal(msg)
	case <-time.After(50 * time.Millisecond):
	}
}

// newMaxInFlightConsumer returns a consumer owning partition 0 of topic, with
// independent processing and error backoff so failures rewind instead of pause.
func newMaxInFlightConsumer(tb testing.TB, maxInFlight int) (*franzConsumer, *kgo.Client, *pc, *componenttest.Telemetry) {
	return newIndependentConsumer(tb, "test", maxInFlight, MessageMarking{After: true}, true)
}

// newCrossFetchConsumer is newMaxInFlightConsumer with window cross_fetch and,
// as cross_fetch requires, a byte cap. The cap is high enough not to limit.
func newCrossFetchConsumer(tb testing.TB, maxInFlight int) (*franzConsumer, *kgo.Client, *pc, *componenttest.Telemetry) {
	consumer, kafkaClient, partitionConsumer, telemetry := newMaxInFlightConsumer(tb, maxInFlight)
	consumer.config.PartitionProcessing.MaxInFlight.Window = InFlightWindowCrossFetch
	consumer.config.PartitionProcessing.MaxInFlight.Bytes = 1 << 20
	return consumer, kafkaClient, partitionConsumer, telemetry
}

func newIndependentConsumer(
	tb testing.TB,
	topic string,
	maxInFlight int,
	marking MessageMarking,
	backoff bool,
) (*franzConsumer, *kgo.Client, *pc, *componenttest.Telemetry) {
	kafkaClient, cfg := mustNewMarkedFakeCluster(tb, kfake.SeedTopics(1, topic))
	cfg.PartitionProcessing.Independent = true
	cfg.PartitionProcessing.MaxInFlight.Records = maxInFlight
	cfg.MessageMarking = marking
	cfg.MessageMarking.OnPermanentError = marking.OnError
	if backoff {
		cfg.ErrorBackOff = configretry.BackOffConfig{
			Enabled:             true,
			InitialInterval:     time.Millisecond,
			RandomizationFactor: 0,
			Multiplier:          1.5,
			MaxInterval:         time.Millisecond,
			MaxElapsedTime:      time.Nanosecond,
		}
	}
	settings, telemetry, _ := mustNewSettings(tb)
	consumer, err := newFranzKafkaConsumer(cfg, settings, []string{topic}, nil, nil)
	require.NoError(tb, err)
	consumer.client = kafkaClient
	consumePartition(tb, kafkaClient, topic)

	ctx, cancel := context.WithCancelCause(tb.Context())
	tb.Cleanup(func() { cancel(nil) })
	partitionConsumer := &pc{
		ctx:    ctx,
		cancel: cancel,
		attrs:  attribute.NewSet(),
		logger: zap.NewNop(),
	}
	// runPartitionWorker creates the window. Tests that call
	// processPartitionBatch directly need one too.
	if maxInFlight > 1 {
		partitionConsumer.window = newInflightWindow(consumer, partitionConsumer)
	}
	partitionConsumer.telemetry = newPartitionTelemetry(consumer.telemetryBuilder, partitionConsumer.attrs)
	consumer.assignments[topicPartition{topic: topic, partition: 0}] = partitionConsumer
	consumer.storeAssignmentSnapshot()
	return consumer, kafkaClient, partitionConsumer, telemetry
}

// offsetBatch builds a fetched batch of n records on partition 0, offsets 0..n-1.
func offsetBatch(n int) kgo.FetchTopicPartition {
	return offsetBatchFrom(0, n)
}

// consumePartition makes kafkaClient consume topic and waits until the group
// has fetched its offsets. Since franz-go v1.22.3 MarkCommitRecords drops marks
// for partitions the group is not consuming, and the tests here mark hand-built
// records on a client created with no topics. The sentinel record stays at
// offset 0 and is never passed to processPartitionBatch.
func consumePartition(tb testing.TB, kafkaClient *kgo.Client, topic string) {
	tb.Helper()
	ctx, cancel := context.WithTimeout(tb.Context(), 30*time.Second)
	defer cancel()

	kafkaClient.AddConsumeTopics(topic)
	require.NoError(tb, kafkaClient.ProduceSync(ctx, &kgo.Record{
		Topic: topic,
		Value: []byte("joined"),
	}).FirstErr())
	for {
		fetches := kafkaClient.PollFetches(ctx)
		require.NoError(tb, fetches.Err())
		if fetches.NumRecords() > 0 {
			return
		}
	}
}

// offsetBatchFrom builds n records on partition 0 starting at offset start.
func offsetBatchFrom(start, n int) kgo.FetchTopicPartition {
	topic := "test"
	records := make([]*kgo.Record, n)
	for i := range records {
		records[i] = &kgo.Record{Topic: topic, Partition: 0, Offset: int64(start + i)}
	}
	return kgo.FetchTopicPartition{
		Topic: topic,
		FetchPartition: kgo.FetchPartition{
			Partition:     0,
			HighWatermark: int64(start + n),
			Records:       records,
		},
	}
}

// BenchmarkProcessPartitionBatchMaxInFlight compares default max_in_flight 1
// with 4. One op is one partition fetch. Consume waits, as a blocked next
// consumer does.
func BenchmarkProcessPartitionBatchMaxInFlight(b *testing.B) {
	const (
		topic       = "test"
		records     = 32
		consumeWait = 2 * time.Millisecond
	)
	batch := offsetBatch(records)
	consume := func(context.Context, *kgo.Record, attribute.Set, *partitionTelemetry) error {
		time.Sleep(consumeWait)
		return nil
	}
	for _, n := range []int{1, 4} {
		b.Run("max_in_flight_"+strconv.Itoa(n), func(b *testing.B) {
			consumer, _, partitionConsumer, _ := newMaxInFlightConsumer(b, n)
			consumer.consumeMessage = consume
			for b.Loop() {
				consumer.processPartitionBatch(partitionConsumer, batch)
			}
		})
	}
}
