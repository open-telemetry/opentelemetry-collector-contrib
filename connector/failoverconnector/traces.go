// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package failoverconnector // import "github.com/open-telemetry/opentelemetry-collector-contrib/connector/failoverconnector"

import (
	"context"
	"errors"

	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/connector"
	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.uber.org/zap"
)

type tracesRouter struct {
	*baseFailoverRouter[consumer.Traces]
}

func newTracesRouter(provider consumerProvider[consumer.Traces], cfg *Config, set connector.Settings) (*tracesRouter, error) {
	failover, err := newBaseFailoverRouter(provider, cfg, set)
	if err != nil {
		return nil, err
	}
	return &tracesRouter{baseFailoverRouter: failover}, nil
}

// Consume is the traces-specific consumption method
func (f *tracesRouter) Consume(ctx context.Context, td ptrace.Traces) error {
	select {
	case <-f.notifyRetry:
		ok, err := f.sampleRetryConsumers(ctx, td)
		// if unable to revive any connection, use the current pipeline again
		if !ok {
			return f.consumeByHealthyPipeline(ctx, td)
		}
		// if connection was successful, propagate the error back
		// It is possible for the error to be non-nil here
		return err
	default:
		return f.consumeByHealthyPipeline(ctx, td)
	}
}

// consumeByHealthyPipeline will consume the traces by the current healthy level
func (f *tracesRouter) consumeByHealthyPipeline(ctx context.Context, td ptrace.Traces) error {
	for {
		tc, idx := f.getCurrentConsumer()
		if idx >= len(f.cfg.PipelinePriority) {
			return errNoValidPipeline
		}

		// Preserve the original data for later attempts.
		data := td
		if tc.Capabilities().MutatesData {
			data = ptrace.NewTraces()
			td.CopyTo(data)
		}
		if err := tc.ConsumeTraces(ctx, data); err != nil {
			if f.shouldFailoverOnError(err) {
				if f.cfg.FailoverMode == FailoverModeBatch {
					return f.failoverBatch(idx, err, consumeTracesFunc(ctx, td))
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
func (f *tracesRouter) sampleRetryConsumers(ctx context.Context, td ptrace.Traces) (bool, error) {
	stableIndex := f.pS.CurrentPipeline()
	for i := range stableIndex {
		consumer := f.getConsumerAtIndex(i)
		data := td
		if consumer.Capabilities().MutatesData {
			data = ptrace.NewTraces()
			td.CopyTo(data)
		}
		err := consumer.ConsumeTraces(ctx, data)
		// if the returned error is not considered as failure
		// reset the pipeline to healthy
		if err == nil || !f.shouldFailoverOnError(err) {
			f.pS.ResetHealthyPipeline(i)
			return true, err
		}
	}
	return false, nil
}

// consumeTracesFunc returns a function that sends td to a level, copying it first
// if the level mutates data.
func consumeTracesFunc(ctx context.Context, td ptrace.Traces) func(consumer.Traces) error {
	return func(c consumer.Traces) error {
		data := td
		if c.Capabilities().MutatesData {
			data = ptrace.NewTraces()
			td.CopyTo(data)
		}
		return c.ConsumeTraces(ctx, data)
	}
}

type tracesFailover struct {
	component.StartFunc
	component.ShutdownFunc

	config   *Config
	failover *tracesRouter
	logger   *zap.Logger
}

func (*tracesFailover) Capabilities() consumer.Capabilities {
	return consumer.Capabilities{MutatesData: false}
}

// ConsumeTraces will try to export to the current set priority level and handle failover in the case of an error
func (f *tracesFailover) ConsumeTraces(ctx context.Context, td ptrace.Traces) error {
	return f.failover.Consume(ctx, td)
}

func (f *tracesFailover) Shutdown(context.Context) error {
	if f.failover != nil {
		f.failover.Shutdown()
	}
	return nil
}

func newTracesToTraces(set connector.Settings, cfg component.Config, traces consumer.Traces) (connector.Traces, error) {
	config := cfg.(*Config)
	tr, ok := traces.(connector.TracesRouterAndConsumer)
	if !ok {
		return nil, errors.New("consumer is not of type TracesRouter")
	}

	failover, err := newTracesRouter(tr.Consumer, config, set)
	if err != nil {
		return nil, err
	}

	return &tracesFailover{
		config:   config,
		failover: failover,
		logger:   set.Logger,
	}, nil
}
