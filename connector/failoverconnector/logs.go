// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package failoverconnector // import "github.com/open-telemetry/opentelemetry-collector-contrib/connector/failoverconnector"
import (
	"context"
	"errors"

	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/connector"
	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.uber.org/zap"
)

type logsRouter struct {
	*baseFailoverRouter[consumer.Logs]
}

func newLogsRouter(provider consumerProvider[consumer.Logs], cfg *Config, set connector.Settings) (*logsRouter, error) {
	failover, err := newBaseFailoverRouter(provider, cfg, set)
	if err != nil {
		return nil, err
	}
	return &logsRouter{baseFailoverRouter: failover}, nil
}

// Consume is the logs-specific consumption method
func (f *logsRouter) Consume(ctx context.Context, ld plog.Logs) error {
	select {
	case <-f.notifyRetry:
		ok, err := f.sampleRetryConsumers(ctx, ld)
		// if unable to revive any connection, use the current pipeline again
		if !ok {
			return f.consumeByHealthyPipeline(ctx, ld)
		}
		// if connection was successful, propagate the error upstream
		// it is possible for the error to be non-nil here
		return err
	default:
		return f.consumeByHealthyPipeline(ctx, ld)
	}
}

// consumeByHealthyPipeline will consume the logs by the current healthy level
func (f *logsRouter) consumeByHealthyPipeline(ctx context.Context, ld plog.Logs) error {
	for {
		tc, idx := f.getCurrentConsumer()
		if idx >= len(f.cfg.PipelinePriority) {
			return errNoValidPipeline
		}

		// Preserve the original data for later attempts.
		data := ld
		if tc.Capabilities().MutatesData {
			data = plog.NewLogs()
			ld.CopyTo(data)
		}
		if err := tc.ConsumeLogs(ctx, data); err != nil {
			if f.shouldFailoverOnError(err) {
				if f.cfg.FailoverMode == FailoverModeBatch {
					return f.failoverBatch(idx, err, consumeLogsFunc(ctx, ld))
				}
				f.reportConsumerError(idx, err)
				continue
			}
			return err
		}

		return nil
	}
}

// sampleRetryConsumers iterates through all unhealthy consumers to re-establish a healthy connection
// Return true if connection was successful
func (f *logsRouter) sampleRetryConsumers(ctx context.Context, ld plog.Logs) (bool, error) {
	stableIndex := f.pS.CurrentPipeline()
	for i := range stableIndex {
		consumer := f.getConsumerAtIndex(i)
		data := ld
		if consumer.Capabilities().MutatesData {
			data = plog.NewLogs()
			ld.CopyTo(data)
		}
		err := consumer.ConsumeLogs(ctx, data)
		// if the returned error is nil
		// or not considered as failure - reset the pipeline to healthy
		if err == nil || !f.shouldFailoverOnError(err) {
			f.pS.ResetHealthyPipeline(i)
			return true, err
		}
	}
	return false, nil
}

// consumeLogsFunc returns a function that sends ld to a level, copying it first
// if the level mutates data.
func consumeLogsFunc(ctx context.Context, ld plog.Logs) func(consumer.Logs) error {
	return func(c consumer.Logs) error {
		data := ld
		if c.Capabilities().MutatesData {
			data = plog.NewLogs()
			ld.CopyTo(data)
		}
		return c.ConsumeLogs(ctx, data)
	}
}

type logsFailover struct {
	component.StartFunc
	component.ShutdownFunc

	config   *Config
	failover *logsRouter
	logger   *zap.Logger
}

func (*logsFailover) Capabilities() consumer.Capabilities {
	return consumer.Capabilities{MutatesData: false}
}

// ConsumeLogs will try to export to the current set priority level and handle failover in the case of an error
func (f *logsFailover) ConsumeLogs(ctx context.Context, ld plog.Logs) error {
	return f.failover.Consume(ctx, ld)
}

func (f *logsFailover) Shutdown(context.Context) error {
	if f.failover != nil {
		f.failover.Shutdown()
	}
	return nil
}

func newLogsToLogs(set connector.Settings, cfg component.Config, logs consumer.Logs) (connector.Logs, error) {
	config := cfg.(*Config)
	lr, ok := logs.(connector.LogsRouterAndConsumer)
	if !ok {
		return nil, errors.New("consumer is not of type LogsRouter")
	}

	failover, err := newLogsRouter(lr.Consumer, config, set)
	if err != nil {
		return nil, err
	}

	return &logsFailover{
		config:   config,
		failover: failover,
		logger:   set.Logger,
	}, nil
}
