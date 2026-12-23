// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package failoverconnector // import "github.com/open-telemetry/opentelemetry-collector-contrib/connector/failoverconnector"
import (
	"context"
	"errors"

	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/connector"
	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.uber.org/zap"
)

type metricsRouter struct {
	*baseFailoverRouter[consumer.Metrics]
}

func newMetricsRouter(provider consumerProvider[consumer.Metrics], cfg *Config, set connector.Settings) (*metricsRouter, error) {
	failover, err := newBaseFailoverRouter(provider, cfg, set)
	if err != nil {
		return nil, err
	}
	return &metricsRouter{baseFailoverRouter: failover}, nil
}

// Consume is the metrics-specific consumption method
func (f *metricsRouter) Consume(ctx context.Context, md pmetric.Metrics) error {
	select {
	case <-f.notifyRetry:
		ok, err := f.sampleRetryConsumers(ctx, md)
		// if unable to revive any connection, use the current pipeline again
		if !ok {
			return f.consumeByHealthyPipeline(ctx, md)
		}
		// if connection was successful, propagate the error back
		// It is possible for the error to be non-nil here
		return err
	default:
		return f.consumeByHealthyPipeline(ctx, md)
	}
}

// consumeByHealthyPipeline will consume the metrics by the current healthy level
func (f *metricsRouter) consumeByHealthyPipeline(ctx context.Context, md pmetric.Metrics) error {
	for {
		tc, idx := f.getCurrentConsumer()
		if idx >= len(f.cfg.PipelinePriority) {
			return errNoValidPipeline
		}

		// Preserve the original data for later attempts.
		data := md
		if tc.Capabilities().MutatesData {
			data = pmetric.NewMetrics()
			md.CopyTo(data)
		}
		if err := tc.ConsumeMetrics(ctx, data); err != nil {
			if f.shouldFailoverOnError(err) {
				if f.cfg.FailoverMode == FailoverModeBatch {
					return f.failoverBatch(idx, err, consumeMetricsFunc(ctx, md))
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
func (f *metricsRouter) sampleRetryConsumers(ctx context.Context, md pmetric.Metrics) (bool, error) {
	stableIndex := f.pS.CurrentPipeline()
	for i := range stableIndex {
		consumer := f.getConsumerAtIndex(i)
		data := md
		if consumer.Capabilities().MutatesData {
			data = pmetric.NewMetrics()
			md.CopyTo(data)
		}
		err := consumer.ConsumeMetrics(ctx, data)
		// if the returned error is not considered as failure
		// reset the pipeline to healthy
		if err == nil || !f.shouldFailoverOnError(err) {
			f.pS.ResetHealthyPipeline(i)
			return true, err
		}
	}
	return false, nil
}

// consumeMetricsFunc returns a function that sends md to a level, copying it first
// if the level mutates data.
func consumeMetricsFunc(ctx context.Context, md pmetric.Metrics) func(consumer.Metrics) error {
	return func(c consumer.Metrics) error {
		data := md
		if c.Capabilities().MutatesData {
			data = pmetric.NewMetrics()
			md.CopyTo(data)
		}
		return c.ConsumeMetrics(ctx, data)
	}
}

type metricsFailover struct {
	component.StartFunc
	component.ShutdownFunc

	config   *Config
	failover *metricsRouter
	logger   *zap.Logger
}

func (*metricsFailover) Capabilities() consumer.Capabilities {
	return consumer.Capabilities{MutatesData: false}
}

// ConsumeMetrics will try to export to the current set priority level and handle failover in the case of an error
func (f *metricsFailover) ConsumeMetrics(ctx context.Context, md pmetric.Metrics) error {
	return f.failover.Consume(ctx, md)
}

func (f *metricsFailover) Shutdown(context.Context) error {
	if f.failover != nil {
		f.failover.Shutdown()
	}
	return nil
}

func newMetricsToMetrics(set connector.Settings, cfg component.Config, metrics consumer.Metrics) (connector.Metrics, error) {
	config := cfg.(*Config)
	mr, ok := metrics.(connector.MetricsRouterAndConsumer)
	if !ok {
		return nil, errors.New("consumer is not of type MetricsRouter")
	}

	failover, err := newMetricsRouter(mr.Consumer, config, set)
	if err != nil {
		return nil, err
	}

	return &metricsFailover{
		config:   config,
		failover: failover,
		logger:   set.Logger,
	}, nil
}
