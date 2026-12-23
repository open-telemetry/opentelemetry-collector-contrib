// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package metricstransformprocessor

import (
	"math"
	"regexp"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/coreinternal/aggregateutil"
)

func TestAggregateExponentialHistogramPreservesInputOnError(t *testing.T) {
	for _, name := range []string{"labels", "label values"} {
		t.Run(name, func(t *testing.T) {
			m := pmetric.NewMetric()
			dps := m.SetEmptyExponentialHistogram().DataPoints()
			for i, offset := range []int32{-1, math.MaxInt32} {
				p := dps.AppendEmpty()
				p.SetCount(1)
				p.SetScale(22)
				p.Attributes().PutStr("key", []string{"a", "b"}[i])
				p.Positive().SetOffset(offset)
				p.Positive().BucketCounts().Append(1)
			}
			before := pmetric.NewMetric()
			m.CopyTo(before)
			var err error
			if name == "labels" {
				err = aggregateLabelsOp(m, []string{}, aggregateutil.Sum)
			} else {
				err = aggregateLabelValuesOp(m, &internalOperation{
					configOperation:     &operation{Label: "key", NewValue: "combined", AggregationType: aggregateutil.Sum},
					aggregatedValuesSet: map[string]bool{"a": true, "b": true},
				})
			}
			require.ErrorContains(t, err, "exceeds budget")
			require.Equal(t, before, m)
		})
	}
}

func TestCombineExponentialHistogramPreservesInputOnError(t *testing.T) {
	md := pmetric.NewMetrics()
	metrics := md.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty().Metrics()
	for i, offset := range []int32{-1, math.MaxInt32} {
		m := metrics.AppendEmpty()
		m.SetName([]string{"metric_a", "metric_b"}[i])
		p := m.SetEmptyExponentialHistogram().DataPoints().AppendEmpty()
		p.SetScale(22)
		p.SetCount(1)
		p.Positive().SetOffset(offset)
		p.Positive().BucketCounts().Append(1)
	}
	before := pmetric.NewMetrics()
	md.CopyTo(before)
	core, logs := observer.New(zap.WarnLevel)
	processor := newMetricsTransformProcessor(zap.New(core), []internalTransform{{
		MetricIncludeFilter: internalFilterRegexp{include: regexp.MustCompile("^metric_.*$")},
		Action:              Combine,
		NewName:             "combined",
		AggregationType:     aggregateutil.Sum,
	}})
	out, err := processor.processMetrics(t.Context(), md)
	require.NoError(t, err)
	require.Equal(t, before, out)
	require.Len(t, logs.All(), 1)
	require.Contains(t, logs.All()[0].Message, "exceeds budget")
}
