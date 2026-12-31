// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package failoverconnector // import "github.com/open-telemetry/opentelemetry-collector-contrib/connector/failoverconnector"
import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/config/configoptional"
	"go.opentelemetry.io/collector/connector"
	"go.opentelemetry.io/collector/connector/connectortest"
	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/exporter/exporterhelper"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pipeline"

	"github.com/open-telemetry/opentelemetry-collector-contrib/connector/failoverconnector/internal/metadata"
)

var errLogsConsumer = errors.New("Error from ConsumeLogs")

func TestLogsWithErrorCondition(t *testing.T) {
	var first, second consumertest.LogsSink
	firstID := pipeline.NewIDWithName(pipeline.SignalLogs, "first")
	secondID := pipeline.NewIDWithName(pipeline.SignalLogs, "second")
	cfg := &Config{
		PipelinePriority: [][]pipeline.ID{{firstID}, {secondID}},
		RetryInterval:    time.Hour,
		Condition:        configoptional.Some(ConditionsConfig{ErrorCond: &ErrorCondition{Contains: []string{"network failure", "connection refused"}}}),
	}
	router := connector.NewLogsRouter(map[pipeline.ID]consumer.Logs{firstID: &first, secondID: &second})
	conn, err := NewFactory().CreateLogsToLogs(t.Context(), connectortest.NewNopSettings(metadata.Type), cfg, router.(consumer.Logs))
	require.NoError(t, err)
	f := conn.(*logsFailover)
	defer func() {
		assert.NoError(t, f.Shutdown(t.Context()))
	}()
	data := sampleLog()
	nonMatching := errors.New("queue full")
	f.failover.ModifyConsumerAtIndex(0, consumertest.NewErr(nonMatching))
	require.ErrorIs(t, f.ConsumeLogs(t.Context(), data), nonMatching)
	assert.Equal(t, 0, f.failover.TestGetCurrentConsumerIndex())
	assert.Empty(t, second.AllLogs())
	f.failover.ModifyConsumerAtIndex(0, consumertest.NewErr(errors.New("CONNECTION REFUSED")))
	require.NoError(t, f.ConsumeLogs(t.Context(), data))
	assert.Equal(t, 1, f.failover.TestGetCurrentConsumerIndex())
	require.NoError(t, f.ConsumeLogs(t.Context(), data))
	assert.Len(t, second.AllLogs(), 2)
}

func TestLogsWithBatchFailoverMode(t *testing.T) {
	var first, second, third consumertest.LogsSink
	firstID := pipeline.NewIDWithName(pipeline.SignalLogs, "first")
	secondID := pipeline.NewIDWithName(pipeline.SignalLogs, "second")
	thirdID := pipeline.NewIDWithName(pipeline.SignalLogs, "third")
	cfg := &Config{
		PipelinePriority: [][]pipeline.ID{{firstID}, {secondID}, {thirdID}},
		Condition:        configoptional.Some(ConditionsConfig{ErrorCond: &ErrorCondition{Contains: []string{"invalid argument"}}}),
		FailoverMode:     FailoverModeBatch,
	}
	router := connector.NewLogsRouter(map[pipeline.ID]consumer.Logs{firstID: &first, secondID: &second, thirdID: &third})
	conn, err := NewFactory().CreateLogsToLogs(t.Context(), connectortest.NewNopSettings(metadata.Type), cfg, router.(consumer.Logs))
	require.NoError(t, err)
	f := conn.(*logsFailover)
	defer func() {
		assert.NoError(t, f.Shutdown(t.Context()))
	}()

	data := sampleLog()
	matching := errors.New("invalid argument")
	f.failover.ModifyConsumerAtIndex(0, consumertest.NewErr(matching))
	f.failover.ModifyConsumerAtIndex(1, consumertest.NewErr(matching))
	require.NoError(t, f.ConsumeLogs(t.Context(), data))
	assert.Len(t, third.AllLogs(), 1)

	third.Reset()
	nonMatching := errors.New("queue full")
	f.failover.ModifyConsumerAtIndex(1, consumertest.NewErr(nonMatching))
	require.ErrorIs(t, f.ConsumeLogs(t.Context(), data), nonMatching)
	assert.Empty(t, third.AllLogs())

	f.failover.ModifyConsumerAtIndex(1, consumertest.NewErr(matching))
	f.failover.ModifyConsumerAtIndex(2, consumertest.NewErr(matching))
	require.ErrorIs(t, f.ConsumeLogs(t.Context(), data), matching)
	assert.Equal(t, 0, f.failover.TestGetCurrentConsumerIndex())
}

func TestLogsRegisterConsumers(t *testing.T) {
	var sinkFirst, sinkSecond, sinkThird consumertest.LogsSink
	logsFirst := pipeline.NewIDWithName(pipeline.SignalLogs, "logs/first")
	logsSecond := pipeline.NewIDWithName(pipeline.SignalLogs, "logs/second")
	logsThird := pipeline.NewIDWithName(pipeline.SignalLogs, "logs/third")

	cfg := &Config{
		PipelinePriority: [][]pipeline.ID{{logsFirst}, {logsSecond}, {logsThird}},
		RetryInterval:    50 * time.Millisecond,
		QueueSettings:    configoptional.Some(exporterhelper.NewDefaultQueueConfig()),
	}

	router := connector.NewLogsRouter(map[pipeline.ID]consumer.Logs{
		logsFirst:  &sinkFirst,
		logsSecond: &sinkSecond,
		logsThird:  &sinkThird,
	})

	conn, err := NewFactory().CreateLogsToLogs(t.Context(),
		connectortest.NewNopSettings(metadata.Type), cfg, router.(consumer.Logs))

	wrappedConn := conn.(*wrappedLogsConnector)
	failoverRouter := wrappedConn.GetFailoverRouter()
	defer func() {
		assert.NoError(t, wrappedConn.Shutdown(t.Context()))
	}()

	require.NoError(t, err)
	require.NotNil(t, conn)

	lc := failoverRouter.TestGetConsumerAtIndex(0)
	lc1 := failoverRouter.TestGetConsumerAtIndex(1)
	lc2 := failoverRouter.TestGetConsumerAtIndex(2)

	require.Equal(t, lc, &sinkFirst)
	require.Equal(t, lc1, &sinkSecond)
	require.Equal(t, lc2, &sinkThird)
}

func TestLogsWithValidFailover(t *testing.T) {
	var sinkFirst, sinkSecond, sinkThird consumertest.LogsSink
	logsFirst := pipeline.NewIDWithName(pipeline.SignalLogs, "logs/first")
	logsSecond := pipeline.NewIDWithName(pipeline.SignalLogs, "logs/second")
	logsThird := pipeline.NewIDWithName(pipeline.SignalLogs, "logs/third")

	cfg := &Config{
		PipelinePriority: [][]pipeline.ID{{logsFirst}, {logsSecond}, {logsThird}},
		RetryInterval:    50 * time.Millisecond,
	}

	router := connector.NewLogsRouter(map[pipeline.ID]consumer.Logs{
		logsFirst:  &sinkFirst,
		logsSecond: &sinkSecond,
		logsThird:  &sinkThird,
	})

	conn, err := NewFactory().CreateLogsToLogs(t.Context(),
		connectortest.NewNopSettings(metadata.Type), cfg, router.(consumer.Logs))

	require.NoError(t, err)

	failoverConnector := conn.(*logsFailover)
	failoverConnector.failover.ModifyConsumerAtIndex(0, consumertest.NewErr(errLogsConsumer))
	defer func() {
		assert.NoError(t, failoverConnector.Shutdown(t.Context()))
	}()

	ld := sampleLog()

	require.Eventually(t, func() bool {
		return consumeLogsAndCheckStable(failoverConnector, 1, ld)
	}, 3*time.Second, 5*time.Millisecond)
}

func TestLogsWithFailoverError(t *testing.T) {
	var sinkFirst, sinkSecond, sinkThird consumertest.LogsSink
	logsFirst := pipeline.NewIDWithName(pipeline.SignalLogs, "logs/first")
	logsSecond := pipeline.NewIDWithName(pipeline.SignalLogs, "logs/second")
	logsThird := pipeline.NewIDWithName(pipeline.SignalLogs, "logs/third")

	cfg := &Config{
		PipelinePriority: [][]pipeline.ID{{logsFirst}, {logsSecond}, {logsThird}},
		RetryInterval:    50 * time.Millisecond,
	}

	router := connector.NewLogsRouter(map[pipeline.ID]consumer.Logs{
		logsFirst:  &sinkFirst,
		logsSecond: &sinkSecond,
		logsThird:  &sinkThird,
	})

	conn, err := NewFactory().CreateLogsToLogs(t.Context(),
		connectortest.NewNopSettings(metadata.Type), cfg, router.(consumer.Logs))

	require.NoError(t, err)

	failoverConnector := conn.(*logsFailover)
	failoverConnector.failover.ModifyConsumerAtIndex(0, consumertest.NewErr(errLogsConsumer))
	failoverConnector.failover.ModifyConsumerAtIndex(1, consumertest.NewErr(errLogsConsumer))
	failoverConnector.failover.ModifyConsumerAtIndex(2, consumertest.NewErr(errLogsConsumer))
	defer func() {
		assert.NoError(t, failoverConnector.Shutdown(t.Context()))
	}()

	ld := sampleLog()

	assert.EqualError(t, conn.ConsumeLogs(t.Context(), ld), "All provided pipelines return errors")
}

func TestLogsWithQueue(t *testing.T) {
	var sinkFirst, sinkSecond, sinkThird consumertest.LogsSink
	logsFirst := pipeline.NewIDWithName(pipeline.SignalLogs, "logs/first")
	logsSecond := pipeline.NewIDWithName(pipeline.SignalLogs, "logs/second")
	logsThird := pipeline.NewIDWithName(pipeline.SignalLogs, "logs/third")

	cfg := &Config{
		PipelinePriority: [][]pipeline.ID{{logsFirst}, {logsSecond}, {logsThird}},
		RetryInterval:    50 * time.Millisecond,
		QueueSettings:    configoptional.Some(exporterhelper.NewDefaultQueueConfig()),
	}

	router := connector.NewLogsRouter(map[pipeline.ID]consumer.Logs{
		logsFirst:  &sinkFirst,
		logsSecond: &sinkSecond,
		logsThird:  &sinkThird,
	})

	conn, err := NewFactory().CreateLogsToLogs(t.Context(),
		connectortest.NewNopSettings(metadata.Type), cfg, router.(consumer.Logs))

	require.NoError(t, err)

	failoverConnector := conn.(*wrappedLogsConnector)
	lRouter := failoverConnector.GetFailoverRouter()
	lRouter.ModifyConsumerAtIndex(0, consumertest.NewErr(errLogsConsumer))
	lRouter.ModifyConsumerAtIndex(1, consumertest.NewErr(errLogsConsumer))
	lRouter.ModifyConsumerAtIndex(2, consumertest.NewErr(errLogsConsumer))
	defer func() {
		assert.NoError(t, failoverConnector.Shutdown(t.Context()))
	}()

	ld := sampleLog()

	assert.NoError(t, conn.ConsumeLogs(t.Context(), ld))
}

// deadlineCapturingLogsConsumer records ctx.Deadline() observed during ConsumeLogs.
type deadlineCapturingLogsConsumer struct {
	consumer.Logs
	once        sync.Once
	called      chan struct{}
	hasDeadline bool
	deadline    time.Time
}

func (c *deadlineCapturingLogsConsumer) ConsumeLogs(ctx context.Context, ld plog.Logs) error {
	c.once.Do(func() {
		c.deadline, c.hasDeadline = ctx.Deadline()
		close(c.called)
	})
	return c.Logs.ConsumeLogs(ctx, ld)
}

// TestLogsQueueDoesNotImposeDownstreamDeadline verifies that when the failover connector's
// sending_queue is enabled, the wrapped exporterhelper does not impose its default 5s timeout
// on the downstream pipeline's ctx — see https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/48567.
func TestLogsQueueDoesNotImposeDownstreamDeadline(t *testing.T) {
	sink := &consumertest.LogsSink{}
	capture := &deadlineCapturingLogsConsumer{Logs: sink, called: make(chan struct{})}

	logsFirst := pipeline.NewIDWithName(pipeline.SignalLogs, "logs/first")
	cfg := &Config{
		PipelinePriority: [][]pipeline.ID{{logsFirst}},
		RetryInterval:    50 * time.Millisecond,
		QueueSettings:    configoptional.Some(exporterhelper.NewDefaultQueueConfig()),
	}
	router := connector.NewLogsRouter(map[pipeline.ID]consumer.Logs{
		logsFirst: capture,
	})

	conn, err := NewFactory().CreateLogsToLogs(t.Context(),
		connectortest.NewNopSettings(metadata.Type), cfg, router.(consumer.Logs))
	require.NoError(t, err)

	failoverConnector := conn.(*wrappedLogsConnector)
	require.NoError(t, failoverConnector.Start(t.Context(), componenttest.NewNopHost()))
	defer func() {
		assert.NoError(t, failoverConnector.Shutdown(t.Context()))
	}()

	require.NoError(t, conn.ConsumeLogs(t.Context(), sampleLog()))

	select {
	case <-capture.called:
	case <-time.After(2 * time.Second):
		t.Fatal("downstream consumer was not called within 2s")
	}

	assert.False(t, capture.hasDeadline,
		"downstream ctx should not carry a deadline imposed by the failover connector, got %v (in %s)",
		capture.deadline, time.Until(capture.deadline))
}

func consumeLogsAndCheckStable(conn *logsFailover, idx int, lr plog.Logs) bool {
	_ = conn.ConsumeLogs(context.Background(), lr)
	stableIndex := conn.failover.pS.CurrentPipeline()
	return stableIndex == idx
}

func sampleLog() plog.Logs {
	l := plog.NewLogs()
	rl := l.ResourceLogs().AppendEmpty()
	rl.Resource().Attributes().PutStr("test", "logs-test")
	rl.ScopeLogs().AppendEmpty().LogRecords().AppendEmpty()
	return l
}
