// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package loadbalancingexporter

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/config/configoptional"
	"go.opentelemetry.io/collector/config/configretry"
	"go.opentelemetry.io/collector/consumer/consumererror"
	"go.opentelemetry.io/collector/exporter/exporterhelper"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/sdk/metric/metricdata/metricdatatest"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/loadbalancingexporter/internal/metadatatest"
)

func TestTraceRetryCountsOnlyTerminalSpanFailures(t *testing.T) {
	for _, tc := range []struct {
		name      string
		recover   bool
		dropRoute bool
	}{
		{name: "temporary gateway recovers", recover: true},
		{name: "retry budget expires"},
		{name: "retry budget expires after gateway list empties", dropRoute: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			testTel := componenttest.NewTelemetry()
			defer func() { require.NoError(t, testTel.Shutdown(ctx)) }()
			params := metadatatest.NewSettings(testTel)
			logCore, logs := observer.New(zap.InfoLevel)
			params.Logger = zap.New(logCore)
			cfg := simpleConfig()
			cfg.BackOffConfig = configretry.BackOffConfig{
				Enabled:         true,
				InitialInterval: 5 * time.Millisecond,
				Multiplier:      1,
				MaxInterval:     5 * time.Millisecond,
				MaxElapsedTime:  100 * time.Millisecond,
			}
			queue := exporterhelper.NewDefaultQueueConfig()
			queue.WaitForResult = true
			batch := exporterhelper.NewDefaultBatchConfig()
			batch.FlushTimeout = time.Millisecond
			queue.Batch = configoptional.Some(batch)
			cfg.QueueSettings = configoptional.Some(queue)

			lb := &loadBalancer{
				res:       &mockResolver{},
				ring:      newHashRing([]string{"good", "retry", "reject"}),
				exporters: make(map[string]*wrappedExporter),
			}
			temporaryErr := errors.New("gateway unavailable")
			var goodCalls, retryCalls, rejectCalls atomic.Int64
			for endpoint, consume := range map[string]func(context.Context, ptrace.Traces) error{
				"good": func(_ context.Context, td ptrace.Traces) error {
					goodCalls.Add(1)
					assert.Equal(t, 3, td.SpanCount())
					return nil
				},
				"retry": func(_ context.Context, td ptrace.Traces) error {
					attempt := retryCalls.Add(1)
					assert.Equal(t, 2, td.SpanCount())
					if tc.recover && attempt > 1 {
						return nil
					}
					if tc.dropRoute {
						lb.onBackendChanges(nil)
					}
					return temporaryErr
				},
				"reject": func(_ context.Context, td ptrace.Traces) error {
					rejectCalls.Add(1)
					assert.Equal(t, 1, td.SpanCount())
					return consumererror.NewPermanent(errors.New("invalid data"))
				},
			} {
				address := endpointWithPort(endpoint)
				lb.exporters[address] = newWrappedExporter(newMockTracesExporter(consume), address)
			}
			input := ptrace.NewTraces()
			spans := input.ResourceSpans().AppendEmpty().ScopeSpans().AppendEmpty().Spans()
			for endpoint, count := range map[string]int{"good": 3, "retry": 2, "reject": 1} {
				id := traceIDForEndpoint(t, lb.ring, endpoint)
				for range count {
					spans.AppendEmpty().SetTraceID(id)
				}
			}

			exp, err := newTracesExporter(params, cfg)
			require.NoError(t, err)
			exp.loadBalancer = lb
			queued, err := newTraceRetryExporter(ctx, params, cfg, exp)
			require.NoError(t, err)
			require.NoError(t, queued.Start(ctx, componenttest.NewNopHost()))
			defer func() { require.NoError(t, queued.Shutdown(ctx)) }()

			offered := input.SpanCount()
			err = queued.ConsumeTraces(ctx, input)
			assert.EqualValues(t, 1, goodCalls.Load())
			assert.EqualValues(t, 1, rejectCalls.Load())
			if !tc.dropRoute {
				assert.Greater(t, retryCalls.Load(), int64(1))
			}
			assert.NotZero(t, logs.FilterMessageSnippet("Will retry the request").FilterField(zap.String("stage", "retry")).Len())
			metadatatest.AssertEqualLoadbalancerPermanentlyRejectedSpans(t, testTel,
				[]metricdata.DataPoint[int64]{{Value: 1}}, metricdatatest.IgnoreTimestamp(), metricdatatest.IgnoreExemplars())
			if tc.recover {
				require.NoError(t, err)
				_, err = testTel.GetMetric("otelcol_loadbalancer_retry_failed_spans")
				require.Error(t, err)
				return
			}

			require.ErrorContains(t, err, "no more retries left")
			// The Collector's generic counter observes the original request outside the retry loop.
			genericFailure, metricErr := testTel.GetMetric("otelcol_exporter_send_failed_spans")
			require.NoError(t, metricErr)
			failurePoints := genericFailure.Data.(metricdata.Sum[int64]).DataPoints
			require.Len(t, failurePoints, 1)
			assert.EqualValues(t, offered, failurePoints[0].Value)
			metadatatest.AssertEqualLoadbalancerRetryFailedSpans(t, testTel,
				[]metricdata.DataPoint[int64]{{Value: 2}}, metricdatatest.IgnoreTimestamp(), metricdatatest.IgnoreExemplars())
		})
	}
}
