// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package prometheusremotewrite // import "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/translator/prometheusremotewrite"

import (
	"errors"
	"fmt"
	"math"

	"github.com/prometheus/common/model"
	"github.com/prometheus/prometheus/model/histogram"
	"github.com/prometheus/prometheus/model/value"
	writev2 "github.com/prometheus/prometheus/prompb/io/prometheus/write/v2"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.uber.org/multierr"
)

// explicitToNHCBHistogramV2 is the RW2 wrapper around explicitToNHCB (see
// histograms.go); it produces a writev2.Histogram with custom buckets.
func explicitToNHCBHistogramV2(pt pmetric.HistogramDataPoint) (writev2.Histogram, error) {
	timestamp := convertTimeStamp(pt.Timestamp())
	startTimestamp := convertTimeStamp(pt.StartTimestamp())

	if pt.Flags().NoRecordedValue() {
		// Staleness is signaled by a stale-NaN Sum; Count is ignored.
		// https://prometheus.io/docs/specs/native_histograms/#staleness-markers
		return writev2.Histogram{
			Schema:         histogram.CustomBucketsSchema,
			Sum:            math.Float64frombits(value.StaleNaN),
			Timestamp:      timestamp,
			StartTimestamp: startTimestamp,
		}, nil
	}

	h, fh, err := explicitToNHCB(pt)
	if err != nil {
		return writev2.Histogram{}, err
	}
	var out writev2.Histogram
	switch {
	case h != nil:
		out = writev2.FromIntHistogram(startTimestamp, timestamp, h)
	case fh != nil:
		out = writev2.FromFloatHistogram(startTimestamp, timestamp, fh)
	default:
		return writev2.Histogram{}, errors.New("convertnhcb produced neither an integer nor a float histogram")
	}
	return out, nil
}

func (c *prometheusConverterV2) addExponentialHistogramDataPoints(dataPoints pmetric.ExponentialHistogramDataPointSlice,
	resource pcommon.Resource, scope pcommon.InstrumentationScope, schemaURL string, settings Settings, name string, metadata metadata,
) error {
	var errs error
	symbolize := func(s string) uint32 { return c.symbolTable.Symbolize(s) }
	for x := 0; x < dataPoints.Len(); x++ {
		pt := dataPoints.At(x)

		histogram, err := exponentialToNativeHistogramV2(pt)
		if err != nil {
			errs = multierr.Append(errs, err)
			continue
		}

		lbls, err := createAttributes(resource, pt.Attributes(), scope, schemaURL, settings.ExternalLabels, nil, true, c.labelNamer, settings.DisableScopeInfo, model.MetricNameLabel, name)
		if err != nil {
			errs = multierr.Append(errs, err)
			continue
		}

		ts := c.getOrCreateTimeSeries(lbls, metadata)
		ts.Histograms = append(ts.Histograms, histogram)

		exemplars := getPromExemplarsV2[pmetric.ExponentialHistogramDataPoint](pt, symbolize)
		ts.Exemplars = append(ts.Exemplars, exemplars...)
	}

	return errs
}

// exponentialToNativeHistogramV2 translates OTel Exponential Histogram data point
// to Prometheus Native Histogram.
func exponentialToNativeHistogramV2(p pmetric.ExponentialHistogramDataPoint) (writev2.Histogram, error) {
	scale := p.Scale()
	if scale < -4 {
		return writev2.Histogram{},
			fmt.Errorf("cannot convert exponential to native histogram."+
				" Scale must be >= -4, was %d", scale)
	}
	if !p.Flags().NoRecordedValue() && !p.HasSum() {
		return writev2.Histogram{}, errors.New("cannot convert exponential to native histogram: sum is not set")
	}

	var scaleDown int32
	if scale > 8 {
		scaleDown = scale - 8
		scale = 8
	}

	timestamp := convertTimeStamp(p.Timestamp())
	// Cumulative histograms count from their start timestamp, which is the
	// created timestamp Prometheus expects.
	startTimestamp := convertTimeStamp(p.StartTimestamp())
	if p.Flags().NoRecordedValue() {
		// Staleness is signaled by a stale-NaN Sum; Count is 0 and ZeroCount/buckets are left empty.
		// https://prometheus.io/docs/specs/native_histograms/#staleness-markers
		return writev2.Histogram{
			Schema:         scale,
			ZeroThreshold:  p.ZeroThreshold(),
			Sum:            math.Float64frombits(value.StaleNaN),
			Timestamp:      timestamp,
			StartTimestamp: startTimestamp,
		}, nil
	}

	pSpans, pDeltas := convertBucketsLayoutV2(p.Positive(), scaleDown)
	nSpans, nDeltas := convertBucketsLayoutV2(p.Negative(), scaleDown)

	h := writev2.Histogram{
		// The counter reset detection must be compatible with Prometheus to
		// safely set ResetHint to NO. This is not ensured currently.
		// Sending a sample that triggers counter reset but with ResetHint==NO
		// would lead to Prometheus panic as it does not double check the hint.
		// Thus we're explicitly saying UNKNOWN here, which is always safe.
		// TODO: using created time stamp should be accurate, but we
		// need to know here if it was used for the detection.
		// Ref: https://github.com/open-telemetry/opentelemetry-collector-contrib/pull/28663#issuecomment-1810577303
		// Counter reset detection in Prometheus: https://github.com/prometheus/prometheus/blob/f997c72f294c0f18ca13fa06d51889af04135195/tsdb/chunkenc/histogram.go#L232
		ResetHint: writev2.Histogram_RESET_HINT_UNSPECIFIED,
		Schema:    scale,

		ZeroCount:     &writev2.Histogram_ZeroCountInt{ZeroCountInt: p.ZeroCount()},
		ZeroThreshold: p.ZeroThreshold(),

		PositiveSpans:  pSpans,
		PositiveDeltas: pDeltas,
		NegativeSpans:  nSpans,
		NegativeDeltas: nDeltas,

		Timestamp:      timestamp,
		StartTimestamp: startTimestamp,
		Sum:            p.Sum(),
		Count:          &writev2.Histogram_CountInt{CountInt: p.Count()},
	}
	return h, nil
}

// convertBucketsLayoutV2 translates OTel Exponential Histogram dense buckets
// representation to Prometheus Native Histogram sparse bucket representation.
//
// The translation logic is taken from the client_golang `histogram.go#makeBuckets`
// function, see `makeBuckets` https://github.com/prometheus/client_golang/blob/main/prometheus/histogram.go
// The bucket indexes conversion was adjusted, since OTel exp. histogram bucket
// index 0 corresponds to the range (1, base] while Prometheus bucket index 0
// to the range (base 1].
//
// scaleDown is the factor by which the buckets are scaled down. In other words 2^scaleDown buckets will be merged into one.
func convertBucketsLayoutV2(buckets pmetric.ExponentialHistogramDataPointBuckets, scaleDown int32) ([]writev2.BucketSpan, []int64) {
	var spans []writev2.BucketSpan
	deltas := convertBuckets(buckets, scaleDown, func(offset int32) {
		spans = append(spans, writev2.BucketSpan{Offset: offset})
	}, func() {
		spans[len(spans)-1].Length++
	})
	return spans, deltas
}
