// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package prometheusremotewrite // import "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/translator/prometheusremotewrite"

import (
	"math"
	"strconv"

	"github.com/prometheus/common/model"
	"github.com/prometheus/otlptranslator"
	promLabels "github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/model/value"
	"github.com/prometheus/prometheus/prompb"
	writev2 "github.com/prometheus/prometheus/prompb/io/prometheus/write/v2"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/pmetric"
	conventions "go.opentelemetry.io/otel/semconv/v1.43.0"
	"go.uber.org/multierr"

	prometheustranslator "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/translator/prometheus"
)

type bucketBoundsDataV2 struct {
	ts    *writev2.TimeSeries
	bound float64
}

// byBucketBoundsDataV2 enables the usage of sort.Sort() with a slice of bucket bounds
type byBucketBoundsDataV2 []bucketBoundsDataV2

func (m byBucketBoundsDataV2) Len() int           { return len(m) }
func (m byBucketBoundsDataV2) Less(i, j int) bool { return m[i].bound < m[j].bound }
func (m byBucketBoundsDataV2) Swap(i, j int)      { m[i], m[j] = m[j], m[i] }

// addResourceTargetInfoV2 converts the resource to the target info metric.
func (c *prometheusConverterV2) addResourceTargetInfoV2(resource pcommon.Resource, settings Settings, timestamp pcommon.Timestamp) error {
	if settings.DisableTargetInfo || timestamp == 0 {
		return nil
	}

	attributes := resource.Attributes()
	if attributes.Len() == 0 {
		return nil
	}
	var identifyingAttrs []string
	if !prometheustranslator.KeepIdentifyingResourceAttributesGate.IsEnabled() {
		identifyingAttrs = []string{
			string(conventions.ServiceNamespaceKey),
			string(conventions.ServiceNameKey),
			string(conventions.ServiceInstanceIDKey),
		}
		nonIdentifyingAttrsCount := attributes.Len()
		for _, a := range identifyingAttrs {
			_, haveAttr := attributes.Get(a)
			if haveAttr {
				nonIdentifyingAttrsCount--
			}
		}
		if nonIdentifyingAttrsCount == 0 {
			// If we only have job + instance, then target_info isn't useful, so don't add it.
			return nil
		}
	}

	name := otlptranslator.TargetInfoMetricName
	if settings.Namespace != "" {
		// TODO what to do with this in case of full utf-8 support?
		name = settings.Namespace + "_" + name
	}

	labels, err := createAttributes(resource, attributes, pcommon.NewInstrumentationScope(), "", settings.ExternalLabels, identifyingAttrs, false, c.labelNamer, settings.DisableScopeInfo, model.MetricNameLabel, name)
	if err != nil {
		return err
	}
	haveIdentifier := false
	for _, l := range labels {
		if l.Name == model.JobLabel || l.Name == model.InstanceLabel {
			haveIdentifier = true
			break
		}
	}

	if !haveIdentifier {
		// We need at least one identifying label to generate target_info.
		return nil
	}

	sample := &writev2.Sample{
		Value: float64(1),
		// convert ns to ms
		Timestamp: convertTimeStamp(timestamp),
	}
	c.addSample(sample, labels, metadata{
		Type: writev2.Metadata_METRIC_TYPE_GAUGE,
		Help: "Target metadata",
	})
	return nil
}

// addSampleWithLabels is a helper function to create and add a sample with labels
func (c *prometheusConverterV2) addSampleWithLabels(sampleValue float64, timestamp, startTimestamp int64, noRecordedValue bool,
	baseName string, baseLabels []prompb.Label, labelName, labelValue string, metadata metadata,
) *writev2.TimeSeries {
	sample := &writev2.Sample{
		Value:          sampleValue,
		Timestamp:      timestamp,
		StartTimestamp: startTimestamp,
	}
	if noRecordedValue {
		sample.Value = math.Float64frombits(value.StaleNaN)
	}
	if labelName != "" && labelValue != "" {
		return c.addSample(sample, createLabels(baseName, baseLabels, labelName, labelValue), metadata)
	}
	return c.addSample(sample, createLabels(baseName, baseLabels), metadata)
}

func (c *prometheusConverterV2) addSummaryDataPoints(dataPoints pmetric.SummaryDataPointSlice, resource pcommon.Resource, scope pcommon.InstrumentationScope, schemaURL string,
	settings Settings, baseName string, metadata metadata,
) error {
	var errs error
	for x := 0; x < dataPoints.Len(); x++ {
		pt := dataPoints.At(x)
		timestamp := convertTimeStamp(pt.Timestamp())
		startTimestamp := convertTimeStamp(pt.StartTimestamp())
		baseLabels, err := createAttributes(resource, pt.Attributes(), scope, schemaURL, settings.ExternalLabels, nil, false, c.labelNamer, settings.DisableScopeInfo)
		if err != nil {
			errs = multierr.Append(errs, err)
			continue
		}
		noRecordedValue := pt.Flags().NoRecordedValue()

		// Add sum and count samples
		c.addSampleWithLabels(pt.Sum(), timestamp, startTimestamp, noRecordedValue, baseName+sumStr, baseLabels, "", "", metadata)
		c.addSampleWithLabels(float64(pt.Count()), timestamp, startTimestamp, noRecordedValue, baseName+countStr, baseLabels, "", "", metadata)

		// Process quantiles
		for i := 0; i < pt.QuantileValues().Len(); i++ {
			qt := pt.QuantileValues().At(i)
			percentileStr := strconv.FormatFloat(qt.Quantile(), 'f', -1, 64)
			c.addSampleWithLabels(qt.Value(), timestamp, startTimestamp, noRecordedValue, baseName, baseLabels, quantileStr, percentileStr, metadata)
		}
	}
	return errs
}

func (c *prometheusConverterV2) addHistogramDataPoints(dataPoints pmetric.HistogramDataPointSlice,
	resource pcommon.Resource, scope pcommon.InstrumentationScope, schemaURL string, settings Settings, baseName string, metadata metadata,
) error {
	var errs error
	for x := 0; x < dataPoints.Len(); x++ {
		pt := dataPoints.At(x)
		timestamp := convertTimeStamp(pt.Timestamp())
		startTimestamp := convertTimeStamp(pt.StartTimestamp())
		baseLabels, err := createAttributes(resource, pt.Attributes(), scope, schemaURL, settings.ExternalLabels, nil, false, c.labelNamer, settings.DisableScopeInfo)
		if err != nil {
			errs = multierr.Append(errs, err)
			continue
		}
		noRecordedValue := pt.Flags().NoRecordedValue()

		// Emit an NHCB series under the base name; with KeepClassicHistograms also keep the classic series.
		// Create the series only on success, so a conversion error leaves no empty series.
		if settings.ConvertExplicitHistogramsToNHCB {
			if h, convErr := explicitToNHCBHistogramV2(pt); convErr != nil {
				errs = multierr.Append(errs, convErr)
			} else {
				ts := c.getOrCreateTimeSeries(createLabels(baseName, baseLabels), metadata)
				ts.Histograms = append(ts.Histograms, h)
				symbolize := func(s string) uint32 { return c.symbolTable.Symbolize(s) }
				ts.Exemplars = append(ts.Exemplars, getPromExemplarsV2[pmetric.HistogramDataPoint](pt, symbolize)...)
			}
			if !settings.KeepClassicHistograms {
				continue
			}
		}

		// If the sum is unset, it indicates the _sum metric point should be
		// omitted
		if pt.HasSum() {
			c.addSampleWithLabels(pt.Sum(), timestamp, startTimestamp, noRecordedValue, baseName+sumStr, baseLabels, "", "", metadata)
		}

		// treat count as a sample in an individual TimeSeries
		c.addSampleWithLabels(float64(pt.Count()), timestamp, startTimestamp, noRecordedValue, baseName+countStr, baseLabels, "", "", metadata)

		// cumulative count for conversion to cumulative histogram
		var cumulativeCount uint64

		var bucketBounds []bucketBoundsDataV2

		// process each bound, based on histograms proto definition, # of buckets = # of explicit bounds + 1
		for i := 0; i < pt.ExplicitBounds().Len() && i < pt.BucketCounts().Len(); i++ {
			bound := pt.ExplicitBounds().At(i)
			cumulativeCount += pt.BucketCounts().At(i)
			boundStr := promLabels.FormatOpenMetricsFloat(bound)
			ts := c.addSampleWithLabels(float64(cumulativeCount), timestamp, startTimestamp, noRecordedValue, baseName+bucketStr, baseLabels, leStr, boundStr, metadata)

			bucketBounds = append(bucketBounds, bucketBoundsDataV2{ts: ts, bound: bound})
		}
		// add le=+Inf bucket
		ts := c.addSampleWithLabels(float64(pt.Count()), timestamp, startTimestamp, noRecordedValue, baseName+bucketStr, baseLabels, leStr, pInfStr, metadata)

		bucketBounds = append(bucketBounds, bucketBoundsDataV2{ts: ts, bound: math.Inf(1)})
		c.addExemplars(pt, bucketBounds)
	}
	return errs
}
