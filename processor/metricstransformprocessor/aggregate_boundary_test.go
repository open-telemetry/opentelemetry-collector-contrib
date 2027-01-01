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

func TestCombineThenAggregateExponentialHistogramPreservesInputOnError(t *testing.T) {
	md := pmetric.NewMetrics()
	metrics := md.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty().Metrics()
	for i, offset := range []int32{0, 16384} {
		m := metrics.AppendEmpty()
		m.SetName([]string{"metric_a", "metric_b"}[i])
		p := m.SetEmptyExponentialHistogram().DataPoints().AppendEmpty()
		p.SetScale(22)
		p.SetCount(1)
		p.Attributes().PutStr("key", []string{"a", "b"}[i])
		p.Positive().SetOffset(offset)
		p.Positive().BucketCounts().Append(1)
	}
	unrelated := metrics.AppendEmpty()
	unrelated.SetName("unrelated")
	unrelated.SetEmptyGauge().DataPoints().AppendEmpty().SetIntValue(42)
	before := pmetric.NewMetrics()
	md.CopyTo(before)
	core, logs := observer.New(zap.WarnLevel)
	processor := newMetricsTransformProcessor(zap.New(core), []internalTransform{{
		MetricIncludeFilter: internalFilterRegexp{include: regexp.MustCompile("^metric_.*$")},
		Action:              Combine,
		NewName:             "combined",
		AggregationType:     aggregateutil.Sum,
		Operations: []internalOperation{{
			configOperation: &operation{
				Action:          aggregateLabels,
				LabelSet:        []string{},
				AggregationType: aggregateutil.Sum,
			},
			labelSetMap: map[string]bool{},
		}},
	}})
	out, err := processor.processMetrics(t.Context(), md)
	require.NoError(t, err)
	require.Equal(t, before, out)
	require.Len(t, logs.All(), 1)
	require.Contains(t, logs.All()[0].Message, "exceeds budget")
}

func TestCombineThenAggregateExponentialHistogram(t *testing.T) {
	md := pmetric.NewMetrics()
	metrics := md.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty().Metrics()
	for i, offset := range []int32{0, 1} {
		m := metrics.AppendEmpty()
		m.SetName([]string{"metric_a", "metric_b"}[i])
		p := m.SetEmptyExponentialHistogram().DataPoints().AppendEmpty()
		p.SetScale(22)
		p.SetCount(1)
		p.Attributes().PutStr("key", []string{"a", "b"}[i])
		p.Positive().SetOffset(offset)
		p.Positive().BucketCounts().Append(1)
	}
	core, logs := observer.New(zap.WarnLevel)
	processor := newMetricsTransformProcessor(zap.New(core), []internalTransform{{
		MetricIncludeFilter: internalFilterRegexp{include: regexp.MustCompile("^metric_.*$")},
		Action:              Combine,
		NewName:             "combined",
		AggregationType:     aggregateutil.Sum,
		Operations: []internalOperation{{
			configOperation: &operation{
				Action:          aggregateLabels,
				LabelSet:        []string{},
				AggregationType: aggregateutil.Sum,
			},
			labelSetMap: map[string]bool{},
		}},
	}})
	out, err := processor.processMetrics(t.Context(), md)
	require.NoError(t, err)
	require.Empty(t, logs.All())
	outMetrics := out.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics()
	require.Equal(t, 1, outMetrics.Len())
	combined := outMetrics.At(0)
	require.Equal(t, "combined", combined.Name())
	dps := combined.ExponentialHistogram().DataPoints()
	require.Equal(t, 1, dps.Len())
	dp := dps.At(0)
	require.Equal(t, uint64(2), dp.Count())
	require.Equal(t, 0, dp.Attributes().Len())
	require.Equal(t, int32(0), dp.Positive().Offset())
	require.Equal(t, []uint64{1, 1}, dp.Positive().BucketCounts().AsRaw())
}

func TestCombineExponentialHistogramPartialAttributeMatchPreservesInputOnError(t *testing.T) {
	md := pmetric.NewMetrics()
	metrics := md.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty().Metrics()
	m := metrics.AppendEmpty()
	m.SetName("metric_a")
	dps := m.SetEmptyExponentialHistogram().DataPoints()
	for i, offset := range []int32{-1, 16384} {
		p := dps.AppendEmpty()
		p.SetScale(22)
		p.SetCount(1)
		p.Attributes().PutStr("key", []string{"a", "b"}[i])
		p.Positive().SetOffset(offset)
		p.Positive().BucketCounts().Append(1)
	}
	m = metrics.AppendEmpty()
	m.SetName("metric_b")
	p := m.SetEmptyExponentialHistogram().DataPoints().AppendEmpty()
	p.SetScale(22)
	p.SetCount(1)
	p.Attributes().PutStr("key", "a")
	p.Positive().SetOffset(math.MaxInt32)
	p.Positive().BucketCounts().Append(1)
	before := pmetric.NewMetrics()
	md.CopyTo(before)
	core, logs := observer.New(zap.WarnLevel)
	processor := newMetricsTransformProcessor(zap.New(core), []internalTransform{{
		MetricIncludeFilter: internalFilterRegexp{
			include:      regexp.MustCompile("^metric_[ab]$"),
			attrMatchers: map[string]StringMatcher{"key": strictMatcher("a")},
		},
		Action:          Combine,
		NewName:         "combined",
		AggregationType: aggregateutil.Sum,
	}})
	out, err := processor.processMetrics(t.Context(), md)
	require.NoError(t, err)
	require.Equal(t, before, out)
	require.Len(t, logs.All(), 1)
	require.Contains(t, logs.All()[0].Message, "exceeds budget")
}

func TestCombinePartialAttributeMatchThenRejectedAggregateLabelsPreservesInput(t *testing.T) {
	md := pmetric.NewMetrics()
	metrics := md.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty().Metrics()
	for _, name := range []string{"metric_a", "metric_b"} {
		m := metrics.AppendEmpty()
		m.SetName(name)
		m.SetEmptyExponentialHistogram()
	}
	for _, tc := range []struct {
		metric, key, group string
		offset             int32
	}{
		{"metric_a", "a", "x", 0},
		{"metric_a", "b", "x", math.MaxInt32},
		{"metric_b", "a", "y", 16384},
	} {
		m := metrics.At(0)
		if tc.metric == "metric_b" {
			m = metrics.At(1)
		}
		p := m.ExponentialHistogram().DataPoints().AppendEmpty()
		p.SetScale(22)
		p.SetCount(1)
		p.Attributes().PutStr("key", tc.key)
		p.Attributes().PutStr("group", tc.group)
		p.Positive().SetOffset(tc.offset)
		p.Positive().BucketCounts().Append(1)
	}
	before := pmetric.NewMetrics()
	md.CopyTo(before)
	core, logs := observer.New(zap.WarnLevel)
	processor := newMetricsTransformProcessor(zap.New(core), []internalTransform{{
		MetricIncludeFilter: internalFilterRegexp{
			include:      regexp.MustCompile("^metric_[ab]$"),
			attrMatchers: map[string]StringMatcher{"key": strictMatcher("a")},
		},
		Action:          Combine,
		NewName:         "combined",
		AggregationType: aggregateutil.Sum,
		Operations: []internalOperation{
			{
				configOperation: &operation{
					Action:   addLabel,
					NewLabel: "stage",
					NewValue: "transformed",
				},
			},
			{
				configOperation: &operation{
					Action:          aggregateLabels,
					LabelSet:        []string{},
					AggregationType: aggregateutil.Sum,
				},
				labelSetMap: map[string]bool{},
			},
		},
	}})
	out, err := processor.processMetrics(t.Context(), md)
	require.NoError(t, err)
	require.Equal(t, before, out)
	require.Len(t, logs.All(), 1)
	require.Contains(t, logs.All()[0].Message, "exceeds budget")
}
