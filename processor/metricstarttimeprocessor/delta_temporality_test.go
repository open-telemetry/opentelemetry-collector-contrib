// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package metricstarttimeprocessor_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/processor/processortest"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/pdatatest/pmetrictest"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/metricstarttimeprocessor"
)

type metricsSink struct{ metrics pmetric.Metrics }

func (*metricsSink) Capabilities() consumer.Capabilities { return consumer.Capabilities{} }
func (s *metricsSink) ConsumeMetrics(_ context.Context, metrics pmetric.Metrics) error {
	metrics.CopyTo(s.metrics)
	return nil
}

func TestNonCumulativeMetricsAreUnchanged(t *testing.T) {
	for _, temporality := range []pmetric.AggregationTemporality{pmetric.AggregationTemporalityDelta, pmetric.AggregationTemporalityUnspecified} {
		for _, strategy := range []string{"true_reset_point", "start_time_metric", "subtract_initial_point"} {
			for _, kind := range []string{"monotonic", "nonmonotonic", "histogram", "exponential"} {
				for _, knownStart := range []bool{false, true} {
					t.Run(temporality.String()+"/"+strategy+"/"+kind+map[bool]string{false: "/unset", true: "/known"}[knownStart], func(t *testing.T) {
						input := pmetric.NewMetrics()
						resource := input.ResourceMetrics().AppendEmpty()
						resource.Resource().Attributes().PutStr("service.name", "test")
						metrics := resource.ScopeMetrics().AppendEmpty().Metrics()
						ref := metrics.AppendEmpty()
						ref.SetName("process_start_time_seconds")
						point := ref.SetEmptyGauge().DataPoints().AppendEmpty()
						point.SetTimestamp(2_000_000_000)
						point.SetDoubleValue(0.25)
						metric := metrics.AppendEmpty()
						metric.SetName("requests")
						for i := range 2 {
							start := pcommon.Timestamp(0)
							if knownStart {
								start = pcommon.Timestamp(500_000_000 + i*1_000_000_000)
							}
							end := pcommon.Timestamp((i + 1) * 1_000_000_000)
							switch kind {
							case "monotonic", "nonmonotonic":
								if i == 0 {
									s := metric.SetEmptySum()
									s.SetAggregationTemporality(temporality)
									s.SetIsMonotonic(kind == "monotonic")
								}
								d := metric.Sum().DataPoints().AppendEmpty()
								d.SetStartTimestamp(start)
								d.SetTimestamp(end)
								d.SetIntValue(int64(i + 1))
								d.Attributes().PutStr("route", "test")
							case "histogram":
								if i == 0 {
									metric.SetEmptyHistogram().SetAggregationTemporality(temporality)
								}
								d := metric.Histogram().DataPoints().AppendEmpty()
								d.SetStartTimestamp(start)
								d.SetTimestamp(end)
								d.SetCount(1)
								d.BucketCounts().FromRaw([]uint64{1})
								d.Attributes().PutStr("route", "test")
							case "exponential":
								if i == 0 {
									metric.SetEmptyExponentialHistogram().SetAggregationTemporality(temporality)
								}
								d := metric.ExponentialHistogram().DataPoints().AppendEmpty()
								d.SetStartTimestamp(start)
								d.SetTimestamp(end)
								d.SetCount(1)
								d.SetZeroCount(1)
								d.Attributes().PutStr("route", "test")
							}
						}
						expected := pmetric.NewMetrics()
						input.CopyTo(expected)
						factory := metricstarttimeprocessor.NewFactory()
						cfg := factory.CreateDefaultConfig().(*metricstarttimeprocessor.Config)
						cfg.Strategy = strategy
						sink := &metricsSink{metrics: pmetric.NewMetrics()}
						proc, err := factory.CreateMetrics(t.Context(), processortest.NewNopSettings(factory.Type()), cfg, sink)
						require.NoError(t, err)
						require.NoError(t, proc.Start(t.Context(), componenttest.NewNopHost()))
						t.Cleanup(func() { require.NoError(t, proc.Shutdown(context.WithoutCancel(t.Context()))) })
						require.NoError(t, proc.ConsumeMetrics(t.Context(), input))
						require.NoError(t, pmetrictest.CompareMetrics(expected, sink.metrics))
					})
				}
			}
		}
	}
}
