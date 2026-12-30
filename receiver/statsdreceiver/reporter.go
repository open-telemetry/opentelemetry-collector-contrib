// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package statsdreceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/statsdreceiver"

import (
	"context"

	"go.opentelemetry.io/collector/receiver"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/statsdreceiver/internal/metadata"
)

// reporter struct implements the transport.Reporter interface to give consistent
// observability per Collector metric observability package.
type reporter struct {
	logger           *zap.Logger
	sugaredLogger    *zap.SugaredLogger // Used for generic debug logging
	receiverAttr     attribute.KeyValue
	telemetryBuilder *metadata.TelemetryBuilder
}

var (
	parseSuccessAttr  = attribute.String("parse_success", "true")
	parseFailureAttr  = attribute.String("parse_success", "false")
	actionDroppedAttr = attribute.String("action", "dropped")
	actionLoggedAttr  = attribute.String("action", "logged")
)

func newReporter(set receiver.Settings) (*reporter, error) {
	telemetryBuilder, err := metadata.NewTelemetryBuilder(set.TelemetrySettings)
	if err != nil {
		return nil, err
	}
	return &reporter{
		logger:           set.Logger,
		sugaredLogger:    set.Logger.Sugar(),
		receiverAttr:     attribute.String("receiver", set.ID.String()),
		telemetryBuilder: telemetryBuilder,
	}, nil
}

func (r *reporter) OnDebugf(template string, args ...any) {
	if r.logger.Check(zap.DebugLevel, "debug") != nil {
		r.sugaredLogger.Debugf(template, args...)
	}
}

func (r *reporter) RecordParseFailure(count int64) {
	r.telemetryBuilder.ReceiverReceivedStatsdMetrics.Add(
		context.Background(),
		count,
		metric.WithAttributes(
			r.receiverAttr,
			parseFailureAttr,
		),
	)
}

func (r *reporter) RecordParseSuccess(count int64) {
	r.telemetryBuilder.ReceiverReceivedStatsdMetrics.Add(
		context.Background(),
		count,
		metric.WithAttributes(
			r.receiverAttr,
			parseSuccessAttr,
		),
	)
}

func (r *reporter) RecordRateLimited(count int64, enforced bool) {
	actionAttr := actionLoggedAttr
	if enforced {
		actionAttr = actionDroppedAttr
	}
	r.telemetryBuilder.ReceiverStatsdRateLimitedMetrics.Add(
		context.Background(),
		count,
		metric.WithAttributes(
			r.receiverAttr,
			actionAttr,
		),
	)
}

func (r *reporter) ReportRateLimited(enforced bool, summary rateLimitSummary) {
	if summary.totalExceeded == 0 {
		return
	}
	r.RecordRateLimited(summary.totalExceeded, enforced)
	if ce := r.logger.Check(zap.InfoLevel, "statsd rate limit exceeded"); ce != nil {
		ce.Write(
			zap.Bool("enforced", enforced),
			zap.Int64("exceeded_lines", summary.totalExceeded),
			zap.Int("offending_clients", summary.offendingClients),
			zap.Int64("overflow_exceeded", summary.overflowExceeded),
			zap.Strings("top_clients", formatClientOffenders(summary.topClients)),
		)
	}
}
