// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package prometheusexporter // import "github.com/open-telemetry/opentelemetry-collector-contrib/exporter/prometheusexporter"

import (
	"cmp"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/prometheus/common/model"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.uber.org/zap"
)

// maxExponentialHistogramExemplars caps the number of exemplars retained across
// aligned delta exponential histogram merges, matching Prometheus client_golang's
// default NativeHistogramMaxExemplars limit.
const maxExponentialHistogramExemplars = 10

// stringBuilderPool is a pool of strings.Builder instances to reduce allocations
var stringBuilderPool = sync.Pool{
	New: func() any {
		return &strings.Builder{}
	},
}

type attributeBuffer struct {
	attrs []string
}

var attributeBufferPool = sync.Pool{
	New: func() any {
		return &attributeBuffer{
			// Pre-allocate capacity of 32 to avoid reallocations for typical metrics
			// which usually have 5-20 attributes. For metrics with >32 attributes,
			// the slice will grow automatically and retain the larger capacity for reuse.
			attrs: make([]string, 0, 32),
		}
	},
}

type accumulatedValue struct {
	// value contains a metric with exactly one aggregated datapoint.
	value pmetric.Metric

	// resourceAttrs contain the resource attributes. They are used to output instance and job labels.
	resourceAttrs pcommon.Map

	// updated indicates when metric was last changed.
	updated time.Time

	// seq is a monotonically increasing sequence number assigned when this entry
	// was stored, used to break equal-timestamp ties in favor of the last-seen resource.
	seq uint64

	scopeName       string
	scopeVersion    string
	scopeSchemaURL  string
	scopeAttributes pcommon.Map
}

type targetInfoCandidate struct {
	attrs pcommon.Map
	ts    pcommon.Timestamp
	seq   uint64
}

// accumulator stores aggregated values of incoming metrics
type accumulator interface {
	// Accumulate stores aggregated metric values
	Accumulate(resourceMetrics pmetric.ResourceMetrics) (processed int)
	// Collect returns a slice with relevant aggregated metrics and their resource attributes,
	// along with deduplicated target_info resource attributes.
	// The number of metrics, resourceAttrs, scopeNames, scopeVersions, scopeSchemaURLs,
	// and scopeAttributes returned will be the same.
	Collect() (metrics []pmetric.Metric, resourceAttrs []pcommon.Map, scopeNames, scopeVersions, scopeSchemaURLs []string, scopeAttributes, targetInfos []pcommon.Map)
	// cleanupExpired removes registered metrics whose last update exceeds the
	// configured expiration, independently of Collect.
	cleanupExpired()
	// activeSeries returns the number of active time series currently retained.
	activeSeries() int64
}

// LastValueAccumulator keeps last value for accumulated metrics
type lastValueAccumulator struct {
	logger *zap.Logger

	registeredMetrics sync.Map
	seriesCount       atomic.Int64
	seq               atomic.Uint64

	// metricExpiration contains duration for which metric
	// should be served after it was updated
	metricExpiration time.Duration
}

func (a *lastValueAccumulator) loadSeries(key string) *accumulatedValue {
	value, _ := a.registeredMetrics.Load(key)
	series, _ := value.(*accumulatedValue)
	return series
}

func (a *lastValueAccumulator) storeSeries(key string, val *accumulatedValue) {
	if _, loaded := a.registeredMetrics.Swap(key, val); !loaded {
		a.seriesCount.Add(1)
	}
}

func (a *lastValueAccumulator) deleteSeries(key any) {
	if _, loaded := a.registeredMetrics.LoadAndDelete(key); loaded {
		a.seriesCount.Add(-1)
	}
}

func (a *lastValueAccumulator) deleteExpiredSeries(key, val any) bool {
	if a.registeredMetrics.CompareAndDelete(key, val) {
		a.seriesCount.Add(-1)
		return true
	}
	return false
}

func (a *lastValueAccumulator) activeSeries() int64 {
	return max(a.seriesCount.Load(), 0)
}

// NewAccumulator returns LastValueAccumulator
func newAccumulator(logger *zap.Logger, metricExpiration time.Duration) accumulator {
	return &lastValueAccumulator{
		logger:           logger,
		metricExpiration: metricExpiration,
	}
}

// Accumulate stores one datapoint per metric
func (a *lastValueAccumulator) Accumulate(rm pmetric.ResourceMetrics) (n int) {
	now := time.Now()
	ilms := rm.ScopeMetrics()
	resourceAttrs := rm.Resource().Attributes()
	seq := a.seq.Add(1)

	for i := 0; i < ilms.Len(); i++ {
		ilm := ilms.At(i)

		metrics := ilm.Metrics()
		for j := 0; j < metrics.Len(); j++ {
			n += a.addMetric(metrics.At(j), ilm.Scope().Name(), ilm.Scope().Version(), ilm.SchemaUrl(), ilm.Scope().Attributes(), resourceAttrs, now, seq)
		}
	}

	return n
}

func (a *lastValueAccumulator) addMetric(metric pmetric.Metric, scopeName, scopeVersion, scopeSchemaURL string, scopeAttributes, resourceAttrs pcommon.Map, now time.Time, seq uint64) int {
	if ce := a.logger.Check(zap.DebugLevel, "accumulating metric"); ce != nil {
		ce.Write(zap.String("metric_name", metric.Name()))
	}

	switch metric.Type() {
	case pmetric.MetricTypeGauge:
		return a.accumulateGauge(metric, scopeName, scopeVersion, scopeSchemaURL, scopeAttributes, resourceAttrs, now, seq)
	case pmetric.MetricTypeSum:
		return a.accumulateSum(metric, scopeName, scopeVersion, scopeSchemaURL, scopeAttributes, resourceAttrs, now, seq)
	case pmetric.MetricTypeHistogram:
		return a.accumulateHistogram(metric, scopeName, scopeVersion, scopeSchemaURL, scopeAttributes, resourceAttrs, now, seq)
	case pmetric.MetricTypeSummary:
		return a.accumulateSummary(metric, scopeName, scopeVersion, scopeSchemaURL, scopeAttributes, resourceAttrs, now, seq)
	case pmetric.MetricTypeExponentialHistogram:
		return a.accumulateExponentialHistogram(metric, scopeName, scopeVersion, scopeSchemaURL, scopeAttributes, resourceAttrs, now, seq)
	default:
		if ce := a.logger.Check(zap.DebugLevel, "failed to translate metric"); ce != nil {
			ce.Write(
				zap.String("data_type", metric.Type().String()),
				zap.String("metric_name", metric.Name()),
			)
		}
	}

	return 0
}

func (a *lastValueAccumulator) accumulateSummary(metric pmetric.Metric, scopeName, scopeVersion, scopeSchemaURL string, scopeAttributes, resourceAttrs pcommon.Map, now time.Time, seq uint64) (n int) {
	dps := metric.Summary().DataPoints()
	for i := 0; i < dps.Len(); i++ {
		ip := dps.At(i)

		signature := timeseriesSignature(scopeName, scopeVersion, scopeSchemaURL, scopeAttributes, metric, ip.Attributes(), resourceAttrs)
		if ip.Flags().NoRecordedValue() {
			a.deleteSeries(signature)
			continue
		}

		mv := a.loadSeries(signature)
		stalePoint := mv != nil &&
			ip.Timestamp().AsTime().Before(mv.value.Summary().DataPoints().At(0).Timestamp().AsTime())

		if stalePoint {
			// Only keep this datapoint if it has a later timestamp.
			continue
		}

		m := copyMetricMetadata(metric)
		ip.CopyTo(m.SetEmptySummary().DataPoints().AppendEmpty())
		a.storeSeries(signature, &accumulatedValue{value: m, resourceAttrs: resourceAttrs, scopeName: scopeName, scopeVersion: scopeVersion, scopeSchemaURL: scopeSchemaURL, scopeAttributes: scopeAttributes, updated: now, seq: seq})
		n++
	}

	return n
}

func (a *lastValueAccumulator) accumulateGauge(metric pmetric.Metric, scopeName, scopeVersion, scopeSchemaURL string, scopeAttributes, resourceAttrs pcommon.Map, now time.Time, seq uint64) (n int) {
	dps := metric.Gauge().DataPoints()
	for i := 0; i < dps.Len(); i++ {
		ip := dps.At(i)

		signature := timeseriesSignature(scopeName, scopeVersion, scopeSchemaURL, scopeAttributes, metric, ip.Attributes(), resourceAttrs)
		if ip.Flags().NoRecordedValue() {
			a.deleteSeries(signature)
			continue
		}

		mv := a.loadSeries(signature)
		if mv == nil {
			m := copyMetricMetadata(metric)
			ip.CopyTo(m.SetEmptyGauge().DataPoints().AppendEmpty())
			a.storeSeries(signature, &accumulatedValue{value: m, resourceAttrs: resourceAttrs, scopeName: scopeName, scopeVersion: scopeVersion, scopeSchemaURL: scopeSchemaURL, scopeAttributes: scopeAttributes, updated: now, seq: seq})
			n++
			continue
		}

		if ip.Timestamp().AsTime().Before(mv.value.Gauge().DataPoints().At(0).Timestamp().AsTime()) {
			// only keep datapoint with latest timestamp
			continue
		}

		m := copyMetricMetadata(metric)
		ip.CopyTo(m.SetEmptyGauge().DataPoints().AppendEmpty())
		a.storeSeries(signature, &accumulatedValue{value: m, resourceAttrs: resourceAttrs, scopeName: scopeName, scopeVersion: scopeVersion, scopeSchemaURL: scopeSchemaURL, scopeAttributes: scopeAttributes, updated: now, seq: seq})
		n++
	}
	return n
}

func (a *lastValueAccumulator) accumulateSum(metric pmetric.Metric, scopeName, scopeVersion, scopeSchemaURL string, scopeAttributes, resourceAttrs pcommon.Map, now time.Time, seq uint64) (n int) {
	doubleSum := metric.Sum()

	// Drop metrics with unspecified aggregations
	if doubleSum.AggregationTemporality() == pmetric.AggregationTemporalityUnspecified {
		if ce := a.logger.Check(zap.DebugLevel, "dropping sum metric with unspecified aggregation temporality"); ce != nil {
			ce.Write(
				zap.String("metric_name", metric.Name()),
				zap.Int("data_points_dropped", doubleSum.DataPoints().Len()),
			)
		}
		return 0
	}

	// Drop non-monotonic and non-cumulative metrics
	if doubleSum.AggregationTemporality() == pmetric.AggregationTemporalityDelta && !doubleSum.IsMonotonic() {
		a.logger.Debug("refusing non-monotonic delta sum metric",
			zap.String("metric_name", metric.Name()),
			zap.Int("data_points_refused", doubleSum.DataPoints().Len()),
			zap.String("reason", "non-monotonic sum with delta aggregation temporality is not supported"))
		return 0
	}

	dps := doubleSum.DataPoints()
	for i := 0; i < dps.Len(); i++ {
		ip := dps.At(i)

		signature := timeseriesSignature(scopeName, scopeVersion, scopeSchemaURL, scopeAttributes, metric, ip.Attributes(), resourceAttrs)
		if ip.Flags().NoRecordedValue() {
			a.deleteSeries(signature)
			continue
		}

		mv := a.loadSeries(signature)
		if mv == nil {
			m := copyMetricMetadata(metric)
			m.SetEmptySum().SetIsMonotonic(metric.Sum().IsMonotonic())
			m.Sum().SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
			ip.CopyTo(m.Sum().DataPoints().AppendEmpty())
			a.storeSeries(signature, &accumulatedValue{value: m, resourceAttrs: resourceAttrs, scopeName: scopeName, scopeVersion: scopeVersion, scopeSchemaURL: scopeSchemaURL, scopeAttributes: scopeAttributes, updated: now, seq: seq})
			n++
			continue
		}

		if ip.Timestamp().AsTime().Before(mv.value.Sum().DataPoints().At(0).Timestamp().AsTime()) {
			// only keep datapoint with latest timestamp
			continue
		}

		// Delta-to-Cumulative
		if doubleSum.AggregationTemporality() == pmetric.AggregationTemporalityDelta && ip.StartTimestamp() == mv.value.Sum().DataPoints().At(0).Timestamp() {
			ip.SetStartTimestamp(mv.value.Sum().DataPoints().At(0).StartTimestamp())
			switch ip.ValueType() {
			case pmetric.NumberDataPointValueTypeInt:
				ip.SetIntValue(ip.IntValue() + mv.value.Sum().DataPoints().At(0).IntValue())
			case pmetric.NumberDataPointValueTypeDouble:
				ip.SetDoubleValue(ip.DoubleValue() + mv.value.Sum().DataPoints().At(0).DoubleValue())
			}
		}

		m := copyMetricMetadata(metric)
		m.SetEmptySum().SetIsMonotonic(metric.Sum().IsMonotonic())
		m.Sum().SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
		ip.CopyTo(m.Sum().DataPoints().AppendEmpty())
		a.storeSeries(signature, &accumulatedValue{value: m, resourceAttrs: resourceAttrs, scopeName: scopeName, scopeVersion: scopeVersion, scopeSchemaURL: scopeSchemaURL, scopeAttributes: scopeAttributes, updated: now, seq: seq})
		n++
	}
	return n
}

func (a *lastValueAccumulator) accumulateHistogram(metric pmetric.Metric, scopeName, scopeVersion, scopeSchemaURL string, scopeAttributes, resourceAttrs pcommon.Map, now time.Time, seq uint64) (n int) {
	histogram := metric.Histogram()
	a.logger.Debug("Accumulate histogram.....")
	dps := histogram.DataPoints()

	for i := 0; i < dps.Len(); i++ {
		ip := dps.At(i)

		signature := timeseriesSignature(scopeName, scopeVersion, scopeSchemaURL, scopeAttributes, metric, ip.Attributes(), resourceAttrs) // uniquely identify this time series you are accumulating for
		if ip.Flags().NoRecordedValue() {
			a.deleteSeries(signature)
			continue
		}

		mv := a.loadSeries(signature)
		if mv == nil {
			// first data point
			m := copyMetricMetadata(metric)
			ip.CopyTo(m.SetEmptyHistogram().DataPoints().AppendEmpty())
			m.Histogram().SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
			a.storeSeries(signature, &accumulatedValue{value: m, resourceAttrs: resourceAttrs, scopeName: scopeName, scopeVersion: scopeVersion, scopeSchemaURL: scopeSchemaURL, scopeAttributes: scopeAttributes, updated: now, seq: seq})
			n++
			continue
		}

		m := copyMetricMetadata(metric)
		m.SetEmptyHistogram().SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
		resAttrs, resSeq := resourceAttrs, seq

		switch histogram.AggregationTemporality() {
		case pmetric.AggregationTemporalityDelta:
			pp := mv.value.Histogram().DataPoints().At(0) // previous aggregated value for time range
			if ip.StartTimestamp().AsTime() != pp.Timestamp().AsTime() {
				// treat misalignment as restart and reset, or violation of single-writer principle and drop
				if ce := a.logger.Check(zap.DebugLevel, "Misaligned starting timestamps"); ce != nil {
					ce.Write(
						zap.String("metric_name", metric.Name()),
						zap.String("ip_start_time", ip.StartTimestamp().String()),
						zap.String("pp_start_time", pp.StartTimestamp().String()),
						zap.String("pp_timestamp", pp.Timestamp().String()),
						zap.String("ip_timestamp", ip.Timestamp().String()),
					)
				}
				if !ip.StartTimestamp().AsTime().After(pp.Timestamp().AsTime()) {
					if ce := a.logger.Check(zap.DebugLevel, "Dropped misaligned histogram datapoint"); ce != nil {
						ce.Write(zap.String("metric_name", metric.Name()))
					}
					continue
				}
				a.logger.Debug("treating it like reset")
				ip.CopyTo(m.Histogram().DataPoints().AppendEmpty())
			} else {
				a.logger.Debug("Accumulate another histogram datapoint")
				accumulateHistogramValues(pp, ip, m.Histogram().DataPoints().AppendEmpty())
				if ip.Timestamp().AsTime().Before(pp.Timestamp().AsTime()) {
					resAttrs = mv.resourceAttrs
					resSeq = mv.seq
				}
			}
		case pmetric.AggregationTemporalityCumulative:
			if ip.Timestamp().AsTime().Before(mv.value.Histogram().DataPoints().At(0).Timestamp().AsTime()) {
				// only keep datapoint with latest timestamp
				continue
			}

			ip.CopyTo(m.Histogram().DataPoints().AppendEmpty())
		default:
			// unsupported temporality
			if ce := a.logger.Check(zap.DebugLevel, "dropping histogram datapoint with unsupported aggregation temporality"); ce != nil {
				ce.Write(
					zap.String("metric_name", metric.Name()),
					zap.String("aggregation_temporality", histogram.AggregationTemporality().String()),
				)
			}
			continue
		}
		a.storeSeries(signature, &accumulatedValue{value: m, resourceAttrs: resAttrs, scopeName: scopeName, scopeVersion: scopeVersion, scopeSchemaURL: scopeSchemaURL, scopeAttributes: scopeAttributes, updated: now, seq: resSeq})
		n++
	}
	return n
}

func (a *lastValueAccumulator) accumulateExponentialHistogram(metric pmetric.Metric, scopeName, scopeVersion, scopeSchemaURL string, scopeAttributes, resourceAttrs pcommon.Map, now time.Time, seq uint64) (n int) {
	expHistogram := metric.ExponentialHistogram()
	a.logger.Debug("Accumulate native histogram.....")
	dps := expHistogram.DataPoints()

	for i := 0; i < dps.Len(); i++ {
		ip := dps.At(i)
		signature := timeseriesSignature(scopeName, scopeVersion, scopeSchemaURL, scopeAttributes, metric, ip.Attributes(), resourceAttrs) // uniquely identify this time series you are accumulating for
		if ip.Flags().NoRecordedValue() {
			a.deleteSeries(signature)
			continue
		}

		mv := a.loadSeries(signature)
		if mv == nil {
			// first data point
			m := copyMetricMetadata(metric)
			ip.CopyTo(m.SetEmptyExponentialHistogram().DataPoints().AppendEmpty())
			m.ExponentialHistogram().SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
			a.storeSeries(signature, &accumulatedValue{value: m, resourceAttrs: resourceAttrs, scopeName: scopeName, scopeVersion: scopeVersion, scopeSchemaURL: scopeSchemaURL, scopeAttributes: scopeAttributes, updated: now, seq: seq})
			n++
			continue
		}

		m := copyMetricMetadata(metric)
		m.SetEmptyExponentialHistogram().SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
		resAttrs, resSeq := resourceAttrs, seq

		switch expHistogram.AggregationTemporality() {
		case pmetric.AggregationTemporalityDelta:
			pp := mv.value.ExponentialHistogram().DataPoints().At(0) // previous aggregated value for time range
			if ip.StartTimestamp().AsTime() != pp.Timestamp().AsTime() {
				// treat misalignment as restart and reset, or violation of single-writer principle and drop
				if ce := a.logger.Check(zap.DebugLevel, "Misaligned starting timestamps"); ce != nil {
					ce.Write(
						zap.String("metric_name", metric.Name()),
						zap.String("ip_start_time", ip.StartTimestamp().String()),
						zap.String("pp_start_time", pp.StartTimestamp().String()),
						zap.String("pp_timestamp", pp.Timestamp().String()),
						zap.String("ip_timestamp", ip.Timestamp().String()),
					)
				}
				if !ip.StartTimestamp().AsTime().After(pp.Timestamp().AsTime()) {
					if ce := a.logger.Check(zap.DebugLevel, "Dropped misaligned histogram datapoint"); ce != nil {
						ce.Write(zap.String("metric_name", metric.Name()))
					}
					continue
				}
				a.logger.Debug("Treating it like reset")
				ip.CopyTo(m.ExponentialHistogram().DataPoints().AppendEmpty())
			} else {
				a.logger.Debug("Accumulate another histogram datapoint")
				accumulateExponentialHistogramValues(pp, ip, m.ExponentialHistogram().DataPoints().AppendEmpty())
				if ip.Timestamp().AsTime().Before(pp.Timestamp().AsTime()) {
					resAttrs = mv.resourceAttrs
					resSeq = mv.seq
				}
			}
		case pmetric.AggregationTemporalityCumulative:
			if ip.Timestamp().AsTime().Before(mv.value.ExponentialHistogram().DataPoints().At(0).Timestamp().AsTime()) {
				// only keep datapoint with latest timestamp
				continue
			}

			ip.CopyTo(m.ExponentialHistogram().DataPoints().AppendEmpty())
		default:
			// unsupported temporality
			if ce := a.logger.Check(zap.DebugLevel, "dropping exponential histogram datapoint with unsupported aggregation temporality"); ce != nil {
				ce.Write(
					zap.String("metric_name", metric.Name()),
					zap.String("aggregation_temporality", expHistogram.AggregationTemporality().String()),
				)
			}
			continue
		}

		// Store the updated metric and advance count
		a.storeSeries(signature, &accumulatedValue{value: m, resourceAttrs: resAttrs, scopeName: scopeName, scopeVersion: scopeVersion, scopeSchemaURL: scopeSchemaURL, scopeAttributes: scopeAttributes, updated: now, seq: resSeq})
		n++
	}

	return n
}

func datapointTimestamp(m pmetric.Metric) pcommon.Timestamp {
	switch m.Type() {
	case pmetric.MetricTypeGauge:
		if dps := m.Gauge().DataPoints(); dps.Len() > 0 {
			return dps.At(0).Timestamp()
		}
	case pmetric.MetricTypeSum:
		if dps := m.Sum().DataPoints(); dps.Len() > 0 {
			return dps.At(0).Timestamp()
		}
	case pmetric.MetricTypeHistogram:
		if dps := m.Histogram().DataPoints(); dps.Len() > 0 {
			return dps.At(0).Timestamp()
		}
	case pmetric.MetricTypeSummary:
		if dps := m.Summary().DataPoints(); dps.Len() > 0 {
			return dps.At(0).Timestamp()
		}
	case pmetric.MetricTypeExponentialHistogram:
		if dps := m.ExponentialHistogram().DataPoints(); dps.Len() > 0 {
			return dps.At(0).Timestamp()
		}
	}
	return 0
}

// Collect returns a slice with relevant aggregated metrics and their resource attributes,
// along with deduplicated target_info resource attributes.
func (a *lastValueAccumulator) Collect() ([]pmetric.Metric, []pcommon.Map, []string, []string, []string, []pcommon.Map, []pcommon.Map) {
	a.logger.Debug("Accumulator collect called")

	var metrics []pmetric.Metric
	var resourceAttrs []pcommon.Map
	var scopeNames []string
	var scopeVersions []string
	var scopeSchemaURLs []string
	var scopeAttributes []pcommon.Map
	var targetInfoWinners map[targetKey]targetInfoCandidate
	expirationTime := time.Now().Add(-a.metricExpiration)

	a.registeredMetrics.Range(func(key, value any) bool {
		v, ok := value.(*accumulatedValue)
		if !ok || v == nil {
			return true
		}
		if expirationTime.After(v.updated) {
			if a.deleteExpiredSeries(key, value) {
				if ce := a.logger.Check(zap.DebugLevel, "metric expired"); ce != nil {
					ce.Write(zap.String("metric_name", v.value.Name()))
				}
			}
			return true
		}

		metrics = append(metrics, v.value)
		resourceAttrs = append(resourceAttrs, v.resourceAttrs)
		scopeNames = append(scopeNames, v.scopeName)
		scopeVersions = append(scopeVersions, v.scopeVersion)
		scopeSchemaURLs = append(scopeSchemaURLs, v.scopeSchemaURL)
		scopeAttributes = append(scopeAttributes, v.scopeAttributes)

		if tKey, ok := extractTargetKey(v.resourceAttrs); ok {
			ts := datapointTimestamp(v.value)
			if targetInfoWinners == nil {
				targetInfoWinners = make(map[targetKey]targetInfoCandidate)
			}
			if existing, exists := targetInfoWinners[tKey]; !exists || ts > existing.ts || (ts == existing.ts && v.seq > existing.seq) {
				targetInfoWinners[tKey] = targetInfoCandidate{
					attrs: v.resourceAttrs,
					ts:    ts,
					seq:   v.seq,
				}
			}
		}
		return true
	})

	var targetInfos []pcommon.Map
	if len(targetInfoWinners) > 0 {
		targetInfos = make([]pcommon.Map, 0, len(targetInfoWinners))
		for _, winner := range targetInfoWinners {
			targetInfos = append(targetInfos, winner.attrs)
		}
	}

	return metrics, resourceAttrs, scopeNames, scopeVersions, scopeSchemaURLs, scopeAttributes, targetInfos
}

// cleanupExpired removes registered metrics that have exceeded the expiration
// time. This is the same expiration logic that Collect() performs inline, but
// can be called independently so that stale time series are evicted even when
// no Prometheus scrape is active.
func (a *lastValueAccumulator) cleanupExpired() {
	expirationTime := time.Now().Add(-a.metricExpiration)
	a.registeredMetrics.Range(func(key, value any) bool {
		v, ok := value.(*accumulatedValue)
		if !ok || v == nil {
			return true
		}
		if expirationTime.After(v.updated) {
			if a.deleteExpiredSeries(key, value) {
				if ce := a.logger.Check(zap.DebugLevel, "metric expired"); ce != nil {
					ce.Write(zap.String("metric_name", v.value.Name()))
				}
			}
		}
		return true
	})
}

func timeseriesSignature(scopeName, scopeVersion, scopeSchemaURL string, scopeAttributes pcommon.Map, metric pmetric.Metric, attributes, resourceAttrs pcommon.Map) string {
	// Get a string builder from the pool
	sb, _ := stringBuilderPool.Get().(*strings.Builder)
	if sb == nil {
		sb = new(strings.Builder)
	}
	defer func() {
		sb.Reset()
		stringBuilderPool.Put(sb)
	}()

	// Get an attribute buffer from the pool for sorting
	attrBuf, _ := attributeBufferPool.Get().(*attributeBuffer)
	if attrBuf == nil {
		attrBuf = &attributeBuffer{}
	}
	defer func() {
		attrBuf.attrs = attrBuf.attrs[:0]
		attributeBufferPool.Put(attrBuf)
	}()

	// Every field is an arbitrary string, so each one is written with its
	// length in front of it. Joining them with a separator alone would let two
	// different time series end up with the same signature.
	writeSignatureField(sb, metric.Name())
	writeSignatureField(sb, metric.Type().String())
	writeSignatureField(sb, scopeName)
	writeSignatureField(sb, scopeVersion)
	writeSignatureField(sb, scopeSchemaURL)

	// Add scope attributes, then metric attributes, each in sorted order
	writeSignatureAttributes(sb, attrBuf, scopeAttributes)
	writeSignatureAttributes(sb, attrBuf, attributes)

	// Add job and instance labels
	if job, ok := extractJob(resourceAttrs); ok {
		writeSignatureField(sb, model.JobLabel)
		writeSignatureField(sb, job)
	}
	if instance, ok := extractInstance(resourceAttrs); ok {
		writeSignatureField(sb, model.InstanceLabel)
		writeSignatureField(sb, instance)
	}

	return sb.String()
}

// writeSignatureField writes field to the signature, preceded by its length.
func writeSignatureField(sb *strings.Builder, field string) {
	sb.WriteString(strconv.Itoa(len(field)))
	sb.WriteByte(':')
	sb.WriteString(field)
}

// writeSignatureAttributes writes the number of attributes to the signature,
// followed by each key and value, length-prefixed, in sorted order.
func writeSignatureAttributes(sb *strings.Builder, attrBuf *attributeBuffer, attributes pcommon.Map) {
	attrBuf.attrs = attrBuf.attrs[:0]
	for k, v := range attributes.All() {
		val := v.AsString()
		attrBuf.attrs = append(attrBuf.attrs, strconv.Itoa(len(k))+":"+k+strconv.Itoa(len(val))+":"+val)
	}
	sort.Strings(attrBuf.attrs)
	sb.WriteString(strconv.Itoa(len(attrBuf.attrs)))
	sb.WriteByte('#')
	for _, attr := range attrBuf.attrs {
		sb.WriteString(attr)
	}
}

func copyMetricMetadata(metric pmetric.Metric) pmetric.Metric {
	m := pmetric.NewMetric()
	m.SetName(metric.Name())
	m.SetDescription(metric.Description())
	m.SetUnit(metric.Unit())

	return m
}

func accumulateHistogramValues(prev, current, dest pmetric.HistogramDataPoint) {
	dest.SetStartTimestamp(prev.StartTimestamp())

	older := prev
	newer := current
	if current.Timestamp().AsTime().Before(prev.Timestamp().AsTime()) {
		older = current
		newer = prev
	}

	newer.Attributes().CopyTo(dest.Attributes())
	dest.SetTimestamp(newer.Timestamp())

	// checking for bucket boundary alignment, optionally re-aggregate on newer boundaries
	match := older.ExplicitBounds().Len() == newer.ExplicitBounds().Len()
	for i := 0; match && i < newer.ExplicitBounds().Len(); i++ {
		match = older.ExplicitBounds().At(i) == newer.ExplicitBounds().At(i)
	}

	if match {
		dest.SetCount(newer.Count() + older.Count())
		dest.SetSum(newer.Sum() + older.Sum())

		// Matching bounds do not guarantee the same number of bucket counts (they
		// may be omitted when there are no bounds). Start from the longer slice so
		// previously accumulated counts are kept, and add the shorter one to it.
		longer, shorter := newer.BucketCounts(), older.BucketCounts()
		if shorter.Len() > longer.Len() {
			longer, shorter = shorter, longer
		}
		counts := longer.AsRaw()
		for i := 0; i < shorter.Len(); i++ {
			counts[i] += shorter.At(i)
		}
		dest.BucketCounts().FromRaw(counts)
		mergeHistogramExemplars(newer.ExplicitBounds().AsRaw(), older.Exemplars(), newer.Exemplars(), dest.Exemplars())
	} else {
		// use new value if bucket bounds do not match
		dest.SetCount(newer.Count())
		dest.SetSum(newer.Sum())
		dest.BucketCounts().FromRaw(newer.BucketCounts().AsRaw())
		newer.Exemplars().CopyTo(dest.Exemplars())
	}

	dest.ExplicitBounds().FromRaw(newer.ExplicitBounds().AsRaw())
}

func exemplarValue(e pmetric.Exemplar) float64 {
	switch e.ValueType() {
	case pmetric.ExemplarValueTypeDouble:
		return e.DoubleValue()
	case pmetric.ExemplarValueTypeInt:
		return float64(e.IntValue())
	default:
		return 0
	}
}

func mergeHistogramExemplars(bounds []float64, older, newer, dest pmetric.ExemplarSlice) {
	if dest.Len() > 0 {
		dest.RemoveIf(func(pmetric.Exemplar) bool { return true })
	}
	if older.Len() == 0 && newer.Len() == 0 {
		return
	}

	sortedBounds := bounds
	if !slices.IsSorted(sortedBounds) {
		sortedBounds = slices.Clone(bounds)
		slices.Sort(sortedBounds)
	}

	type exemplarSlot struct {
		ex  pmetric.Exemplar
		set bool
	}

	slots := make([]exemplarSlot, len(sortedBounds)+1)
	selected := 0
	insert := func(exemplars pmetric.ExemplarSlice) {
		for _, ex := range exemplars.All() {
			val := exemplarValue(ex)
			if math.IsNaN(val) {
				continue
			}
			idx := sort.Search(len(sortedBounds), func(j int) bool {
				return sortedBounds[j] >= val
			})
			if !slots[idx].set {
				slots[idx] = exemplarSlot{ex: ex, set: true}
				selected++
			} else if ex.Timestamp() >= slots[idx].ex.Timestamp() {
				slots[idx].ex = ex
			}
		}
	}

	insert(older)
	insert(newer)

	dest.EnsureCapacity(selected)
	for _, slot := range slots {
		if slot.set {
			slot.ex.CopyTo(dest.AppendEmpty())
		}
	}
}

// calculateBucketUpperBound calculates the upper bound for an exponential histogram bucket
func calculateBucketUpperBound(scale, offset int32, index int) float64 {
	// For exponential histograms with base = 2:
	// Upper bound = 2^(scale + offset + index + 1)
	return math.Pow(2, float64(scale+offset+int32(index)+1))
}

// filterBucketsForZeroThreshold filters buckets that fall below the zero threshold
// and returns the filtered buckets and the additional zero count
func filterBucketsForZeroThreshold(offset int32, counts []uint64, scale int32, zeroThreshold float64) (newOffset int32, filteredCounts []uint64, additionalZeroCount uint64) {
	if len(counts) == 0 || zeroThreshold <= 0 {
		return offset, counts, 0
	}

	additionalZeroCount = uint64(0)
	filteredCounts = make([]uint64, 0, len(counts))
	newOffset = offset

	// Find the first bucket whose upper bound is > zeroThreshold
	for i, count := range counts {
		upperBound := calculateBucketUpperBound(scale, offset, i)
		if upperBound > zeroThreshold {
			filteredCounts = append(filteredCounts, counts[i:]...)
			break
		}
		// This bucket's range falls entirely below the zero threshold
		additionalZeroCount += count
		newOffset = offset + int32(i) + 1 // Move offset to next bucket
	}

	// If all buckets were filtered out, return empty buckets
	if len(filteredCounts) == 0 {
		return 0, nil, additionalZeroCount
	}

	return newOffset, filteredCounts, additionalZeroCount
}

func accumulateExponentialHistogramValues(prev, current, dest pmetric.ExponentialHistogramDataPoint) {
	older := prev
	newer := current
	if current.Timestamp().AsTime().Before(prev.Timestamp().AsTime()) {
		older = current
		newer = prev
	}

	targetScale, ok := mergeScale(prev, current)
	if !ok {
		// The buckets cannot be merged within the limit at any scale, so restart from the newer point.
		newer.CopyTo(dest)
		return
	}

	dest.SetStartTimestamp(older.StartTimestamp())
	newer.Attributes().CopyTo(dest.Attributes())
	dest.SetTimestamp(newer.Timestamp())
	dest.SetScale(targetScale)

	// Determine the new zero threshold (maximum of the two)
	newZeroThreshold := max(prev.ZeroThreshold(), current.ZeroThreshold())
	dest.SetZeroThreshold(newZeroThreshold)

	// Downscale buckets to target scale
	pPosOff, pPosCounts := downscaleBucketSide(prev.Positive().Offset(), prev.Positive().BucketCounts().AsRaw(), prev.Scale(), targetScale)
	pNegOff, pNegCounts := downscaleBucketSide(prev.Negative().Offset(), prev.Negative().BucketCounts().AsRaw(), prev.Scale(), targetScale)
	cPosOff, cPosCounts := downscaleBucketSide(current.Positive().Offset(), current.Positive().BucketCounts().AsRaw(), current.Scale(), targetScale)
	cNegOff, cNegCounts := downscaleBucketSide(current.Negative().Offset(), current.Negative().BucketCounts().AsRaw(), current.Scale(), targetScale)

	// Filter buckets that fall below the new zero threshold
	additionalZeroCount := uint64(0)

	// Filter positive buckets from previous histogram
	if newZeroThreshold > prev.ZeroThreshold() {
		var filteredZeroCount uint64
		pPosOff, pPosCounts, filteredZeroCount = filterBucketsForZeroThreshold(pPosOff, pPosCounts, targetScale, newZeroThreshold)
		additionalZeroCount += filteredZeroCount
	}

	// Filter positive buckets from current histogram
	if newZeroThreshold > current.ZeroThreshold() {
		var filteredZeroCount uint64
		cPosOff, cPosCounts, filteredZeroCount = filterBucketsForZeroThreshold(cPosOff, cPosCounts, targetScale, newZeroThreshold)
		additionalZeroCount += filteredZeroCount
	}

	// Merge the remaining buckets
	mPosOff, mPosCounts := mergeBuckets(pPosOff, pPosCounts, cPosOff, cPosCounts)
	mNegOff, mNegCounts := mergeBuckets(pNegOff, pNegCounts, cNegOff, cNegCounts)

	dest.Positive().SetOffset(mPosOff)
	dest.Positive().BucketCounts().FromRaw(mPosCounts)
	dest.Negative().SetOffset(mNegOff)
	dest.Negative().BucketCounts().FromRaw(mNegCounts)

	// Set zero count including additional counts from filtered buckets
	dest.SetZeroCount(prev.ZeroCount() + current.ZeroCount() + additionalZeroCount)
	dest.SetCount(prev.Count() + current.Count())

	if prev.HasSum() && current.HasSum() {
		dest.SetSum(prev.Sum() + current.Sum())
	}

	switch {
	case prev.HasMin() && current.HasMin():
		dest.SetMin(min(prev.Min(), current.Min()))
	case prev.HasMin():
		dest.SetMin(prev.Min())
	case current.HasMin():
		dest.SetMin(current.Min())
	}

	switch {
	case prev.HasMax() && current.HasMax():
		dest.SetMax(max(prev.Max(), current.Max()))
	case prev.HasMax():
		dest.SetMax(prev.Max())
	case current.HasMax():
		dest.SetMax(current.Max())
	}

	mergeExponentialHistogramExemplars(older.Exemplars(), newer.Exemplars(), dest.Exemplars())
}

func mergeExponentialHistogramExemplars(older, newer, dest pmetric.ExemplarSlice) {
	if dest.Len() > 0 {
		dest.RemoveIf(func(pmetric.Exemplar) bool { return true })
	}

	total := older.Len() + newer.Len()
	if total == 0 {
		return
	}

	if total <= maxExponentialHistogramExemplars {
		if older.Len() == 0 {
			newer.CopyTo(dest)
			return
		}
		if newer.Len() == 0 {
			older.CopyTo(dest)
			return
		}
		dest.EnsureCapacity(total)
		for _, ex := range older.All() {
			ex.CopyTo(dest.AppendEmpty())
		}
		for _, ex := range newer.All() {
			ex.CopyTo(dest.AppendEmpty())
		}
		return
	}

	combined := make([]pmetric.Exemplar, 0, total)
	for _, ex := range older.All() {
		combined = append(combined, ex)
	}
	for _, ex := range newer.All() {
		combined = append(combined, ex)
	}

	slices.SortStableFunc(combined, func(a, b pmetric.Exemplar) int {
		return cmp.Compare(a.Timestamp(), b.Timestamp())
	})

	dest.EnsureCapacity(maxExponentialHistogramExemplars)
	for _, ex := range combined[total-maxExponentialHistogramExemplars:] {
		ex.CopyTo(dest.AppendEmpty())
	}
}

// defaultMergedBucketLimit is the number of buckets each side of a merged exponential histogram
// may cover before it is downscaled. It matches the default maximum size of the OpenTelemetry SDKs.
const defaultMergedBucketLimit = 160

// mergeScale returns the highest scale, no higher than either input scale, at which each side of
// the merged histogram covers at most the larger of defaultMergedBucketLimit and the bucket count
// of any input side. It returns false if no scale is low enough, or if the chosen scale would
// downscale a side whose bucket indexes run past the int32 range.
func mergeScale(prev, current pmetric.ExponentialHistogramDataPoint) (int32, bool) {
	limit := int64(defaultMergedBucketLimit)
	for _, buckets := range []pmetric.ExponentialHistogramDataPointBuckets{prev.Positive(), prev.Negative(), current.Positive(), current.Negative()} {
		limit = max(limit, int64(buckets.BucketCounts().Len()))
	}

	scale := min(prev.Scale(), current.Scale())
	for {
		if mergedBucketSpan(prev.Positive(), prev.Scale(), current.Positive(), current.Scale(), scale) <= limit &&
			mergedBucketSpan(prev.Negative(), prev.Scale(), current.Negative(), current.Scale(), scale) <= limit {
			return scale, !downscalesPastMaxIndex(prev, scale) && !downscalesPastMaxIndex(current, scale)
		}
		if scale == math.MinInt32 {
			return scale, false
		}
		scale--
	}
}

// downscalesPastMaxIndex reports whether downscaling p to targetScale would downscale a side whose
// last bucket index does not fit in an int32.
func downscalesPastMaxIndex(p pmetric.ExponentialHistogramDataPoint, targetScale int32) bool {
	if p.Scale() <= targetScale {
		return false
	}
	for _, buckets := range []pmetric.ExponentialHistogramDataPointBuckets{p.Positive(), p.Negative()} {
		if n := int64(buckets.BucketCounts().Len()); n > 0 && int64(buckets.Offset())+n-1 > math.MaxInt32 {
			return true
		}
	}
	return false
}

// mergedBucketSpan returns the number of buckets that the union of a and b covers at targetScale,
// which must not be higher than scaleA or scaleB.
func mergedBucketSpan(a pmetric.ExponentialHistogramDataPointBuckets, scaleA int32, b pmetric.ExponentialHistogramDataPointBuckets, scaleB, targetScale int32) int64 {
	first, last := int64(math.MaxInt64), int64(math.MinInt64)
	for _, side := range []struct {
		buckets pmetric.ExponentialHistogramDataPointBuckets
		scale   int32
	}{{a, scaleA}, {b, scaleB}} {
		n := int64(side.buckets.BucketCounts().Len())
		if n == 0 {
			continue
		}
		// An arithmetic right shift is a floor division by 2^shift, for any shift amount.
		shift := int64(side.scale) - int64(targetScale)
		offset := int64(side.buckets.Offset())
		first = min(first, offset>>shift)
		last = max(last, (offset+n-1)>>shift)
	}
	if first > last {
		return 0
	}
	return last - first + 1
}

func downscaleBucketSide(offset int32, counts []uint64, fromScale, targetScale int32) (int32, []uint64) {
	if len(counts) == 0 || fromScale <= targetScale {
		return offset, counts
	}
	// The scale difference and the bucket indexes can exceed the int32 range, so compute them in
	// int64. An arithmetic right shift is a floor division by 2^shift for any shift amount.
	shift := int64(fromScale) - int64(targetScale)

	first := int64(offset)
	last := first + int64(len(counts)) - 1
	newOffset := first >> shift
	newLast := last >> shift
	out := make([]uint64, newLast-newOffset+1)
	for i := range counts {
		nk := (first + int64(i)) >> shift
		out[nk-newOffset] += counts[i]
	}
	return int32(newOffset), out
}

func mergeBuckets(offsetA int32, countsA []uint64, offsetB int32, countsB []uint64) (int32, []uint64) {
	if len(countsA) == 0 && len(countsB) == 0 {
		return 0, nil
	}
	if len(countsA) == 0 {
		return offsetB, countsB
	}
	if len(countsB) == 0 {
		return offsetA, countsA
	}
	// Compute the bucket indexes in int64 so that the last index of a side can exceed the int32 range.
	minOffset := int64(min(offsetB, offsetA))
	lastA := int64(offsetA) + int64(len(countsA)) - 1
	lastB := int64(offsetB) + int64(len(countsB)) - 1
	maxLast := max(lastB, lastA)
	newBucketCount := make([]uint64, maxLast-minOffset+1)
	for i := range countsA {
		newBucketCount[int64(offsetA)+int64(i)-minOffset] += countsA[i]
	}
	for i := range countsB {
		newBucketCount[int64(offsetB)+int64(i)-minOffset] += countsB[i]
	}
	return int32(minOffset), newBucketCount
}
