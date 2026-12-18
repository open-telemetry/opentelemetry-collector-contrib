// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package failoverconnector // import "github.com/open-telemetry/opentelemetry-collector-contrib/connector/failoverconnector"
import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/config/configoptional"
	"go.opentelemetry.io/collector/connector"
	"go.opentelemetry.io/collector/connector/connectortest"
	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/consumer/consumererror"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/exporter/exporterhelper"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/collector/pipeline"

	"github.com/open-telemetry/opentelemetry-collector-contrib/connector/failoverconnector/internal/metadata"
)

var errTracesConsumer = errors.New("Error from ConsumeTraces")

func TestTracesRegisterConsumers(t *testing.T) {
	var sinkFirst, sinkSecond, sinkThird consumertest.TracesSink
	tracesFirst := pipeline.NewIDWithName(pipeline.SignalTraces, "traces/first")
	tracesSecond := pipeline.NewIDWithName(pipeline.SignalTraces, "traces/second")
	tracesThird := pipeline.NewIDWithName(pipeline.SignalTraces, "traces/third")

	cfg := &Config{
		PipelinePriority: [][]pipeline.ID{{tracesFirst}, {tracesSecond}, {tracesThird}},
		RetryInterval:    25 * time.Millisecond,
		QueueSettings:    configoptional.Some(exporterhelper.NewDefaultQueueConfig()),
	}

	router := connector.NewTracesRouter(map[pipeline.ID]consumer.Traces{
		tracesFirst:  &sinkFirst,
		tracesSecond: &sinkSecond,
		tracesThird:  &sinkThird,
	})

	conn, err := NewFactory().CreateTracesToTraces(t.Context(),
		connectortest.NewNopSettings(metadata.Type), cfg, router.(consumer.Traces))

	wrappedConn := conn.(*wrappedTracesConnector)
	failoverRouter := wrappedConn.GetFailoverRouter()
	defer func() {
		assert.NoError(t, wrappedConn.Shutdown(t.Context()))
	}()

	require.NoError(t, err)
	require.NotNil(t, conn)

	tc := failoverRouter.getConsumerAtIndex(0)
	tc1 := failoverRouter.TestGetConsumerAtIndex(1)
	tc2 := failoverRouter.TestGetConsumerAtIndex(2)

	require.Equal(t, tc, &sinkFirst)
	require.Equal(t, tc1, &sinkSecond)
	require.Equal(t, tc2, &sinkThird)
}

func TestTracesWithValidFailover(t *testing.T) {
	var sinkFirst, sinkSecond, sinkThird consumertest.TracesSink

	tracesFirst := pipeline.NewIDWithName(pipeline.SignalTraces, "traces/first")
	tracesSecond := pipeline.NewIDWithName(pipeline.SignalTraces, "traces/second")
	tracesThird := pipeline.NewIDWithName(pipeline.SignalTraces, "traces/third")

	cfg := &Config{
		PipelinePriority: [][]pipeline.ID{{tracesFirst}, {tracesSecond}, {tracesThird}},
		RetryInterval:    50 * time.Millisecond,
		QueueSettings:    configoptional.Some(exporterhelper.NewDefaultQueueConfig()),
	}

	router := connector.NewTracesRouter(map[pipeline.ID]consumer.Traces{
		tracesFirst:  &sinkFirst,
		tracesSecond: &sinkSecond,
		tracesThird:  &sinkThird,
	})

	conn, err := NewFactory().CreateTracesToTraces(t.Context(),
		connectortest.NewNopSettings(metadata.Type), cfg, router.(consumer.Traces))

	require.NoError(t, err)

	wrappedConn := conn.(*wrappedTracesConnector)
	failoverRouter := wrappedConn.GetFailoverRouter()
	failoverRouter.ModifyConsumerAtIndex(0, consumertest.NewErr(errTracesConsumer))
	defer func() {
		assert.NoError(t, wrappedConn.Shutdown(t.Context()))
	}()

	tr := sampleTrace()

	require.Eventually(t, func() bool {
		return consumeTracesAndCheckStable(failoverRouter, 1, tr)
	}, 3*time.Second, 5*time.Millisecond)
}

func TestTracesWithFailoverError(t *testing.T) {
	var sinkFirst, sinkSecond, sinkThird consumertest.TracesSink
	tracesFirst := pipeline.NewIDWithName(pipeline.SignalTraces, "traces/first")
	tracesSecond := pipeline.NewIDWithName(pipeline.SignalTraces, "traces/second")
	tracesThird := pipeline.NewIDWithName(pipeline.SignalTraces, "traces/third")

	cfg := &Config{
		PipelinePriority: [][]pipeline.ID{{tracesFirst}, {tracesSecond}, {tracesThird}},
		RetryInterval:    50 * time.Millisecond,
	}

	router := connector.NewTracesRouter(map[pipeline.ID]consumer.Traces{
		tracesFirst:  &sinkFirst,
		tracesSecond: &sinkSecond,
		tracesThird:  &sinkThird,
	})

	conn, err := NewFactory().CreateTracesToTraces(t.Context(),
		connectortest.NewNopSettings(metadata.Type), cfg, router.(consumer.Traces))

	require.NoError(t, err)

	failoverConnector := conn.(*tracesFailover)
	failoverConnector.failover.ModifyConsumerAtIndex(0, consumertest.NewErr(errTracesConsumer))
	failoverConnector.failover.ModifyConsumerAtIndex(1, consumertest.NewErr(errTracesConsumer))
	failoverConnector.failover.ModifyConsumerAtIndex(2, consumertest.NewErr(errTracesConsumer))
	defer func() {
		assert.NoError(t, failoverConnector.Shutdown(t.Context()))
	}()

	tr := sampleTrace()

	assert.EqualError(t, failoverConnector.ConsumeTraces(t.Context(), tr), "All provided pipelines return errors")
}

func TestTracesWithQueue(t *testing.T) {
	var sinkFirst, sinkSecond, sinkThird consumertest.TracesSink
	tracesFirst := pipeline.NewIDWithName(pipeline.SignalTraces, "traces/first")
	tracesSecond := pipeline.NewIDWithName(pipeline.SignalTraces, "traces/second")
	tracesThird := pipeline.NewIDWithName(pipeline.SignalTraces, "traces/third")

	cfg := &Config{
		PipelinePriority: [][]pipeline.ID{{tracesFirst}, {tracesSecond}, {tracesThird}},
		RetryInterval:    50 * time.Millisecond,
		QueueSettings:    configoptional.Some(exporterhelper.NewDefaultQueueConfig()),
	}

	router := connector.NewTracesRouter(map[pipeline.ID]consumer.Traces{
		tracesFirst:  &sinkFirst,
		tracesSecond: &sinkSecond,
		tracesThird:  &sinkThird,
	})

	conn, err := NewFactory().CreateTracesToTraces(t.Context(),
		connectortest.NewNopSettings(metadata.Type), cfg, router.(consumer.Traces))

	require.NoError(t, err)

	wrappedConn := conn.(*wrappedTracesConnector)
	failoverRouter := wrappedConn.GetFailoverRouter()
	failoverRouter.ModifyConsumerAtIndex(0, consumertest.NewErr(errTracesConsumer))
	failoverRouter.ModifyConsumerAtIndex(1, consumertest.NewErr(errTracesConsumer))
	failoverRouter.ModifyConsumerAtIndex(2, consumertest.NewErr(errTracesConsumer))
	defer func() {
		assert.NoError(t, wrappedConn.Shutdown(t.Context()))
	}()

	tr := sampleTrace()

	assert.NoError(t, wrappedConn.ConsumeTraces(t.Context(), tr))
}

func consumeTracesAndCheckStable(router *tracesRouter, idx int, tr ptrace.Traces) bool {
	_ = router.Consume(context.Background(), tr)
	stableIndex := router.pS.CurrentPipeline()
	return stableIndex == idx
}

func sampleTrace() ptrace.Traces {
	tr := ptrace.NewTraces()
	rl := tr.ResourceSpans().AppendEmpty()
	rl.Resource().Attributes().PutStr("conn", "failover")
	span := rl.ScopeSpans().AppendEmpty().Spans().AppendEmpty()
	span.SetName("SampleSpan")
	return tr
}

func TestTracesWithErrorCondition(t *testing.T) {
	var sinkFirst, sinkSecond consumertest.TracesSink

	tracesFirst := pipeline.NewIDWithName(pipeline.SignalTraces, "traces/first")
	tracesSecond := pipeline.NewIDWithName(pipeline.SignalTraces, "traces/second")

	cfg := &Config{
		PipelinePriority: [][]pipeline.ID{{tracesFirst}, {tracesSecond}},
		RetryInterval:    50 * time.Millisecond,
		Condition: configoptional.Some(ConditionsConfig{
			Include: &ConditionMatcher{Error: &ErrorMatcher{Contains: []string{"network failure", "connection refused"}}},
		}),
	}

	router := connector.NewTracesRouter(map[pipeline.ID]consumer.Traces{
		tracesFirst:  &sinkFirst,
		tracesSecond: &sinkSecond,
	})

	conn, err := NewFactory().CreateTracesToTraces(t.Context(),
		connectortest.NewNopSettings(metadata.Type), cfg, router.(consumer.Traces))
	require.NoError(t, err)

	failoverConnector := conn.(*tracesFailover)
	defer func() {
		assert.NoError(t, failoverConnector.Shutdown(t.Context()))
	}()

	tr := sampleTrace()

	// A non-matching error must not trigger failover: it is returned directly
	// and the stable pipeline stays at index 0.
	nonMatching := errors.New("sending_queue is full: data dropped")
	failoverConnector.failover.ModifyConsumerAtIndex(0, consumertest.NewErr(nonMatching))
	require.ErrorIs(t, failoverConnector.ConsumeTraces(t.Context(), tr), nonMatching)
	assert.Equal(t, 0, failoverConnector.failover.TestGetCurrentConsumerIndex())
	assert.Empty(t, sinkSecond.AllTraces(), "failover pipeline must not receive data on non-matching error")

	// A matching error must trigger failover to the next priority level.
	matching := errors.New("connection reset: network failure while exporting")
	failoverConnector.failover.ModifyConsumerAtIndex(0, consumertest.NewErr(matching))
	require.NoError(t, failoverConnector.ConsumeTraces(t.Context(), tr))
	assert.Equal(t, 1, failoverConnector.failover.TestGetCurrentConsumerIndex())
	require.NoError(t, failoverConnector.ConsumeTraces(t.Context(), tr))
	assert.Len(t, sinkSecond.AllTraces(), 2, "subsequent data must reach the second pipeline")
}

func TestTracesConditionWithMultiplePipelinesAtLevel(t *testing.T) {
	connRefused := errors.New("connection refused")
	queueFull := errors.New("queue full")
	permanent := consumererror.NewPermanent(errors.New("bad request"))

	includeConnRefused := ConditionsConfig{
		Include: &ConditionMatcher{Error: &ErrorMatcher{Contains: []string{"connection refused"}}},
	}
	excludePermanent := ConditionsConfig{
		Exclude: &ConditionMatcher{Error: &ErrorMatcher{Class: ErrorClassPermanent}},
	}

	tests := []struct {
		name         string
		cond         ConditionsConfig
		firstErr     error
		alsoFirstErr error
		wantFailover bool
	}{
		{name: "one pipeline matches include", cond: includeConnRefused, firstErr: connRefused, alsoFirstErr: queueFull, wantFailover: true},
		{name: "no pipeline matches include", cond: includeConnRefused, firstErr: queueFull, alsoFirstErr: permanent, wantFailover: false},
		{name: "one pipeline not excluded", cond: excludePermanent, firstErr: permanent, alsoFirstErr: queueFull, wantFailover: true},
		{name: "every pipeline excluded", cond: excludePermanent, firstErr: permanent, alsoFirstErr: consumererror.NewPermanent(connRefused), wantFailover: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var second consumertest.TracesSink
			firstID := pipeline.NewIDWithName(pipeline.SignalTraces, "first")
			alsoFirstID := pipeline.NewIDWithName(pipeline.SignalTraces, "also_first")
			secondID := pipeline.NewIDWithName(pipeline.SignalTraces, "second")
			cfg := &Config{
				PipelinePriority: [][]pipeline.ID{{firstID, alsoFirstID}, {secondID}},
				RetryInterval:    time.Hour,
				Condition:        configoptional.Some(tt.cond),
			}
			router := connector.NewTracesRouter(map[pipeline.ID]consumer.Traces{
				firstID:     consumertest.NewErr(tt.firstErr),
				alsoFirstID: consumertest.NewErr(tt.alsoFirstErr),
				secondID:    &second,
			})
			conn, err := NewFactory().CreateTracesToTraces(t.Context(),
				connectortest.NewNopSettings(metadata.Type), cfg, router.(consumer.Traces))
			require.NoError(t, err)
			f := conn.(*tracesFailover)
			defer func() {
				assert.NoError(t, f.Shutdown(t.Context()))
			}()

			err = f.ConsumeTraces(t.Context(), sampleTrace())
			if tt.wantFailover {
				require.NoError(t, err)
				assert.Equal(t, 1, f.failover.TestGetCurrentConsumerIndex())
				assert.Len(t, second.AllTraces(), 1)
				return
			}
			require.ErrorIs(t, err, tt.firstErr)
			require.ErrorIs(t, err, tt.alsoFirstErr)
			assert.Equal(t, 0, f.failover.TestGetCurrentConsumerIndex())
			assert.Empty(t, second.AllTraces())
		})
	}
}

func TestTracesRetryWithNonMatchingError(t *testing.T) {
	var first, second consumertest.TracesSink
	firstID := pipeline.NewIDWithName(pipeline.SignalTraces, "first")
	secondID := pipeline.NewIDWithName(pipeline.SignalTraces, "second")
	cfg := &Config{
		PipelinePriority: [][]pipeline.ID{{firstID}, {secondID}},
		RetryInterval:    time.Hour,
		Condition:        configoptional.Some(ConditionsConfig{Include: &ConditionMatcher{Error: &ErrorMatcher{Contains: []string{"network failure"}}}}),
	}
	router := connector.NewTracesRouter(map[pipeline.ID]consumer.Traces{firstID: &first, secondID: &second})
	conn, err := NewFactory().CreateTracesToTraces(t.Context(), connectortest.NewNopSettings(metadata.Type), cfg, router.(consumer.Traces))
	require.NoError(t, err)
	f := conn.(*tracesFailover)
	defer func() {
		assert.NoError(t, f.Shutdown(t.Context()))
	}()
	data := sampleTrace()
	f.failover.ModifyConsumerAtIndex(0, consumertest.NewErr(errors.New("network failure")))
	require.NoError(t, f.ConsumeTraces(t.Context(), data))
	assert.Equal(t, 1, f.failover.TestGetCurrentConsumerIndex())
	nonMatching := errors.New("queue full")
	f.failover.ModifyConsumerAtIndex(0, consumertest.NewErr(nonMatching))
	f.failover.notifyRetry <- struct{}{}
	require.ErrorIs(t, f.ConsumeTraces(t.Context(), data), nonMatching)
	assert.Equal(t, 0, f.failover.TestGetCurrentConsumerIndex())
	assert.Len(t, second.AllTraces(), 1, "retry batch must not reach the second pipeline")
}
