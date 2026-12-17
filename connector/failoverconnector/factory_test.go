// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package failoverconnector

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/config/configoptional"
	"go.opentelemetry.io/collector/config/configretry"
	"go.opentelemetry.io/collector/connector"
	"go.opentelemetry.io/collector/connector/connectortest"
	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/consumer/consumererror"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/collector/pipeline"

	"github.com/open-telemetry/opentelemetry-collector-contrib/connector/failoverconnector/internal/metadata"
)

func TestNewFactory(t *testing.T) {
	traces0 := pipeline.NewIDWithName(pipeline.SignalTraces, "0")
	traces1 := pipeline.NewIDWithName(pipeline.SignalTraces, "1")
	traces2 := pipeline.NewIDWithName(pipeline.SignalTraces, "2")
	cfg := &Config{
		PipelinePriority: [][]pipeline.ID{{traces0, traces1}, {traces2}},
		RetryInterval:    5 * time.Minute,
	}

	router := connector.NewTracesRouter(map[pipeline.ID]consumer.Traces{
		traces0: consumertest.NewNop(),
		traces1: consumertest.NewNop(),
		traces2: consumertest.NewNop(),
	})

	conn, err := NewFactory().CreateTracesToTraces(t.Context(),
		connectortest.NewNopSettings(metadata.Type), cfg, router.(consumer.Traces))
	defer func() {
		assert.NoError(t, conn.Shutdown(t.Context()))
	}()

	assert.NoError(t, err)
	assert.NotNil(t, conn)
}

// retryTestConnector abstracts over the signal-specific connectors so the
// retry_on_failure behavior can be checked for every signal.
type retryTestConnector struct {
	// consume sends one batch through the connector.
	consume func() error
	// setFirst replaces the consumer of the first priority level.
	setFirst func(fn func() error)
	// currentIndex returns the index of the current priority level.
	currentIndex func() int
	// secondCount returns the number of batches received by the second priority level.
	secondCount func() int
	shutdown    func() error
}

func newRetryTestConfig(signal pipeline.Signal) *Config {
	retry := configretry.NewDefaultBackOffConfig()
	retry.InitialInterval = time.Millisecond
	retry.MaxInterval = time.Millisecond
	retry.MaxElapsedTime = 5 * time.Second
	return &Config{
		PipelinePriority: [][]pipeline.ID{
			{pipeline.NewIDWithName(signal, "first")},
			{pipeline.NewIDWithName(signal, "second")},
		},
		RetryInterval: time.Hour,
		RetrySettings: retry,
		Condition: configoptional.Some(ConditionsConfig{
			ErrorCond: &ErrorCondition{Contains: []string{"connection refused"}},
		}),
	}
}

func newRetryTestConnectors(t *testing.T) map[string]func() retryTestConnector {
	return map[string]func() retryTestConnector{
		"traces": func() retryTestConnector {
			cfg := newRetryTestConfig(pipeline.SignalTraces)
			var second consumertest.TracesSink
			router := connector.NewTracesRouter(map[pipeline.ID]consumer.Traces{
				cfg.PipelinePriority[0][0]: consumertest.NewNop(),
				cfg.PipelinePriority[1][0]: &second,
			})
			conn, err := NewFactory().CreateTracesToTraces(t.Context(),
				connectortest.NewNopSettings(metadata.Type), cfg, router.(consumer.Traces))
			require.NoError(t, err)
			w := conn.(*wrappedTracesConnector)
			return retryTestConnector{
				consume: func() error { return w.ConsumeTraces(t.Context(), sampleTrace()) },
				setFirst: func(fn func() error) {
					c, _ := consumer.NewTraces(func(context.Context, ptrace.Traces) error { return fn() })
					w.GetFailoverRouter().ModifyConsumerAtIndex(0, c)
				},
				currentIndex: w.GetFailoverRouter().TestGetCurrentConsumerIndex,
				secondCount:  func() int { return len(second.AllTraces()) },
				shutdown:     func() error { return w.Shutdown(t.Context()) },
			}
		},
		"metrics": func() retryTestConnector {
			cfg := newRetryTestConfig(pipeline.SignalMetrics)
			var second consumertest.MetricsSink
			router := connector.NewMetricsRouter(map[pipeline.ID]consumer.Metrics{
				cfg.PipelinePriority[0][0]: consumertest.NewNop(),
				cfg.PipelinePriority[1][0]: &second,
			})
			conn, err := NewFactory().CreateMetricsToMetrics(t.Context(),
				connectortest.NewNopSettings(metadata.Type), cfg, router.(consumer.Metrics))
			require.NoError(t, err)
			w := conn.(*wrappedMetricsConnector)
			return retryTestConnector{
				consume: func() error { return w.ConsumeMetrics(t.Context(), sampleMetric()) },
				setFirst: func(fn func() error) {
					c, _ := consumer.NewMetrics(func(context.Context, pmetric.Metrics) error { return fn() })
					w.GetFailoverRouter().ModifyConsumerAtIndex(0, c)
				},
				currentIndex: w.GetFailoverRouter().TestGetCurrentConsumerIndex,
				secondCount:  func() int { return len(second.AllMetrics()) },
				shutdown:     func() error { return w.Shutdown(t.Context()) },
			}
		},
		"logs": func() retryTestConnector {
			cfg := newRetryTestConfig(pipeline.SignalLogs)
			var second consumertest.LogsSink
			router := connector.NewLogsRouter(map[pipeline.ID]consumer.Logs{
				cfg.PipelinePriority[0][0]: consumertest.NewNop(),
				cfg.PipelinePriority[1][0]: &second,
			})
			conn, err := NewFactory().CreateLogsToLogs(t.Context(),
				connectortest.NewNopSettings(metadata.Type), cfg, router.(consumer.Logs))
			require.NoError(t, err)
			w := conn.(*wrappedLogsConnector)
			return retryTestConnector{
				consume: func() error { return w.ConsumeLogs(t.Context(), sampleLog()) },
				setFirst: func(fn func() error) {
					c, _ := consumer.NewLogs(func(context.Context, plog.Logs) error { return fn() })
					w.GetFailoverRouter().ModifyConsumerAtIndex(0, c)
				},
				currentIndex: w.GetFailoverRouter().TestGetCurrentConsumerIndex,
				secondCount:  func() int { return len(second.AllLogs()) },
				shutdown:     func() error { return w.Shutdown(t.Context()) },
			}
		},
	}
}

func TestRetryOnFailure(t *testing.T) {
	for signal, newConn := range newRetryTestConnectors(t) {
		t.Run(signal, func(t *testing.T) {
			t.Run("non-matching error is retried on the same level", func(t *testing.T) {
				c := newConn()
				defer func() { assert.NoError(t, c.shutdown()) }()

				calls := 0
				c.setFirst(func() error {
					calls++
					if calls < 3 {
						return errors.New("queue full")
					}
					return nil
				})

				require.NoError(t, c.consume())
				assert.Equal(t, 3, calls)
				assert.Equal(t, 0, c.currentIndex())
				assert.Zero(t, c.secondCount())
			})

			t.Run("matching error fails over without retry", func(t *testing.T) {
				c := newConn()
				defer func() { assert.NoError(t, c.shutdown()) }()

				calls := 0
				c.setFirst(func() error {
					calls++
					return errors.New("connection refused")
				})

				require.NoError(t, c.consume())
				assert.Equal(t, 1, calls)
				assert.Equal(t, 1, c.currentIndex())
				assert.Equal(t, 1, c.secondCount())
			})

			t.Run("non-matching permanent error is dropped without retry", func(t *testing.T) {
				c := newConn()
				defer func() { assert.NoError(t, c.shutdown()) }()

				calls := 0
				c.setFirst(func() error {
					calls++
					return consumererror.NewPermanent(errors.New("bad request"))
				})

				err := c.consume()
				require.Error(t, err)
				assert.True(t, consumererror.IsPermanent(err))
				assert.Equal(t, 1, calls)
				assert.Equal(t, 0, c.currentIndex())
				assert.Zero(t, c.secondCount())
			})
		})
	}
}
