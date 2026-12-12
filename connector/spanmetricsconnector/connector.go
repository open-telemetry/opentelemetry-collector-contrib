// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package spanmetricsconnector // import "github.com/open-telemetry/opentelemetry-collector-contrib/connector/spanmetricsconnector"

import (
	"bytes"
	"context"
	"slices"
	"sync"
	"time"

	"github.com/gobwas/glob"
	"github.com/hashicorp/golang-lru/v2/simplelru"
	"github.com/jonboulle/clockwork"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/collector/pdata/xpdata/xhash"
	conventions "go.opentelemetry.io/otel/semconv/v1.43.0"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/connector/spanmetricsconnector/internal/cache"
	"github.com/open-telemetry/opentelemetry-collector-contrib/connector/spanmetricsconnector/internal/metadata"
	"github.com/open-telemetry/opentelemetry-collector-contrib/connector/spanmetricsconnector/internal/metrics"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/coreinternal/traceutil"
	utilattri "github.com/open-telemetry/opentelemetry-collector-contrib/internal/pdatautil"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/expohisto/structure"
)

const (
	serviceNameKey                 = string(conventions.ServiceNameKey)
	spanNameKey                    = "span.name"                          // OpenTelemetry non-standard constant.
	spanKindKey                    = "span.kind"                          // OpenTelemetry non-standard constant.
	statusCodeKey                  = "status.code"                        // OpenTelemetry non-standard constant.
	collectorInstanceKey           = "collector.instance.id"              // OpenTelemetry non-standard constant.
	otelStatusCodeKey              = "otel.status_code"                   // OpenTelemetry non-standard constant.
	instrumentationScopeNameKey    = "span.instrumentation.scope.name"    // OpenTelemetry non-standard constant.
	instrumentationScopeVersionKey = "span.instrumentation.scope.version" // OpenTelemetry non-standard constant.
	metricKeySeparator             = string(byte(0))

	defaultResourceMetricsCacheSize = 1000

	metricNameDuration = "duration"
	metricNameCalls    = "calls"
	metricNameEvents   = "events"
	metricNameSelfTime = "duration_self_time"

	metricAttrSamplingMethod = "sampling.method"

	defaultUnit = metrics.Seconds

	// https://github.com/open-telemetry/opentelemetry-go/blob/3ae002c3caf3e44387f0554dfcbbde2c5aab7909/sdk/metric/internal/aggregate/limit.go#L11C36-L11C50
	overflowKey = "otel.metric.overflow"

	defaultMaxPerDatapoint = 5
)

type dimensionList struct {
	nameDimensions []utilattri.Dimension
	globDimensions []glob.Pattern
}

func (d dimensionList) empty() bool {
	return len(d.nameDimensions) == 0 && len(d.globDimensions) == 0
}

type connectorImp struct {
	lock   sync.Mutex
	logger *zap.Logger
	config Config

	metricsConsumer consumer.Metrics

	// Additional dimensions to add to metrics.
	dimensions dimensionList

	resourceMetrics *cache.Cache[resourceKey, *resourceMetrics]

	resourceMetricsKeyAttributes map[string]struct{}

	keyBuf *bytes.Buffer

	clock   clockwork.Clock
	ticker  clockwork.Ticker
	done    chan struct{}
	started bool

	shutdownOnce sync.Once

	// Event dimensions to add to the events metric.
	eDimensions dimensionList

	// Calls dimensions to add to the events metric.
	callsDimensions dimensionList

	// duration dimensions to add to the events metric.
	durationDimensions dimensionList

	events EventsConfig
	// selfTime is true when the self-time histogram is enabled and histograms are not disabled.
	selfTime bool

	// Tracks the last TimestampUnixNano for delta metrics so that they represent an uninterrupted series. Unused for cumulative span metrics.
	lastDeltaTimestamps *simplelru.LRU[deltaMetricKey, pcommon.Timestamp]

	// Timestamp of the previous flush; used as the delta start time by the
	// opt-in "previous_flush" strategy so backends that read start_time_unix_nano
	// as the point timestamp don't report returning quiet series as stale (#52824).
	lastFlushTimestamp pcommon.Timestamp

	instanceID string
}

type deltaMetricKey struct {
	resource resourceKey
	metric   metrics.Key
}

type resourceMetrics struct {
	histograms         metrics.HistogramMetrics
	selfTimeHistograms metrics.HistogramMetrics
	sums               *metrics.SumMetrics
	events             *metrics.SumMetrics
	attributes         pcommon.Map
	// lastSeen captures when the last data points for this resource were recorded.
	lastSeen time.Time
}

func newDimensions(cfgDims []Dimension) (dimensionList, error) {
	var dims dimensionList
	for i := range cfgDims {
		if cfgDims[i].Glob != "" {
			g, err := glob.Compile(cfgDims[i].Glob, '.')
			if err != nil {
				return dims, err
			}
			dims.globDimensions = append(dims.globDimensions, *g)
			continue
		}
		dim := utilattri.Dimension{Name: cfgDims[i].Name}
		if cfgDims[i].Default != nil {
			val := pcommon.NewValueStr(*cfgDims[i].Default)
			dim.Value = &val
		}
		dims.nameDimensions = append(dims.nameDimensions, dim)
	}
	return dims, nil
}

func newConnector(logger *zap.Logger, config component.Config, clock clockwork.Clock, instanceID string) (*connectorImp, error) {
	logger.Info("Building spanmetrics connector")
	cfg := config.(*Config)
	if cfg.DimensionsCacheSize != 0 {
		logger.Warn("DimensionsCacheSize is deprecated, please use AggregationCardinalityLimit instead.")
	}

	resourceMetricsCache, err := cache.NewCache[resourceKey, *resourceMetrics](cfg.ResourceMetricsCacheSize)
	if err != nil {
		return nil, err
	}

	resourceMetricsKeyAttributes := make(map[string]struct{}, len(cfg.ResourceMetricsKeyAttributes))
	var s struct{}
	for _, attr := range cfg.ResourceMetricsKeyAttributes {
		resourceMetricsKeyAttributes[attr] = s
	}

	var lastDeltaTimestamps *simplelru.LRU[deltaMetricKey, pcommon.Timestamp]
	if cfg.GetAggregationTemporality() == pmetric.AggregationTemporalityDelta &&
		cfg.GetDeltaStartTime() == deltaStartTimePreviousDataPoint {
		lastDeltaTimestamps, err = simplelru.NewLRU(cfg.GetDeltaTimestampCacheSize(), func(k deltaMetricKey, _ pcommon.Timestamp) {
			logger.Debug("Evicting cached delta timestamp", zap.String("key", string(k.metric)), zap.Binary("resource", k.resource[:]))
		})
		if err != nil {
			return nil, err
		}
	}

	dimensions, err := newDimensions(cfg.Dimensions)
	if err != nil {
		return nil, err
	}
	callsDimensions, err := newDimensions(cfg.CallsDimensions)
	if err != nil {
		return nil, err
	}
	eDimensions, err := newDimensions(cfg.Events.Dimensions)
	if err != nil {
		return nil, err
	}
	durationDimensions, err := newDimensions(cfg.Histogram.Dimensions)
	if err != nil {
		return nil, err
	}

	return &connectorImp{
		logger:                       logger,
		config:                       *cfg,
		resourceMetrics:              resourceMetricsCache,
		resourceMetricsKeyAttributes: resourceMetricsKeyAttributes,
		dimensions:                   dimensions,
		keyBuf:                       bytes.NewBuffer(make([]byte, 0, 1024)),
		lastDeltaTimestamps:          lastDeltaTimestamps,
		clock:                        clock,
		ticker:                       clock.NewTicker(cfg.MetricsFlushInterval),
		done:                         make(chan struct{}),
		eDimensions:                  eDimensions,
		callsDimensions:              callsDimensions,
		durationDimensions:           durationDimensions,
		events:                       cfg.Events,
		selfTime:                     cfg.Histogram.SelfTime && !cfg.Histogram.Disable,
		instanceID:                   instanceID,
	}, nil
}

func initHistogramMetrics(cfg Config) metrics.HistogramMetrics {
	if cfg.Histogram.Disable {
		return nil
	}
	if cfg.Histogram.Exponential.HasValue() {
		maxSize := structure.DefaultMaxSize
		if expConfig := cfg.Histogram.Exponential.Get(); expConfig != nil && expConfig.MaxSize != 0 {
			maxSize = expConfig.MaxSize
		}
		return metrics.NewExponentialHistogramMetrics(maxSize, cfg.Exemplars.MaxPerDataPoint, cfg.AggregationCardinalityLimit)
	}

	var bounds []float64
	if cfg.Histogram.Explicit.HasValue() {
		if expConfig := cfg.Histogram.Explicit.Get(); expConfig != nil && expConfig.Buckets != nil {
			bounds = durationsToUnits(expConfig.Buckets, unitDivider(cfg.Histogram.Unit))
		}
	} else {
		switch cfg.Histogram.Unit {
		case metrics.Milliseconds:
			bounds = defaultHistogramBucketsMs
		case metrics.Seconds:
			bounds = make([]float64, len(defaultHistogramBucketsMs))
			for i, v := range defaultHistogramBucketsMs {
				bounds[i] = v / float64(time.Second.Milliseconds())
			}
		}
	}

	return metrics.NewExplicitHistogramMetrics(bounds, cfg.Exemplars.MaxPerDataPoint, cfg.AggregationCardinalityLimit)
}

// initSelfTimeHistogramMetrics builds a histogram aggregator for the optional
// self-time metric using the same bucket/unit settings as duration histograms.
func initSelfTimeHistogramMetrics(cfg Config) metrics.HistogramMetrics {
	if !cfg.Histogram.SelfTime {
		return nil
	}
	return initHistogramMetrics(cfg)
}

// unitDivider returns a unit divider to convert nanoseconds to milliseconds or seconds.
func unitDivider(u metrics.Unit) int64 {
	return map[metrics.Unit]int64{
		metrics.Seconds:      time.Second.Nanoseconds(),
		metrics.Milliseconds: time.Millisecond.Nanoseconds(),
	}[u]
}

func durationsToUnits(vs []time.Duration, unitDivider int64) []float64 {
	vsm := make([]float64, len(vs))
	for i, v := range vs {
		vsm[i] = float64(v.Nanoseconds()) / float64(unitDivider)
	}
	return vsm
}

// Start implements the component.Component interface.
func (p *connectorImp) Start(ctx context.Context, _ component.Host) error {
	p.logger.Info("Starting spanmetrics connector")

	p.started = true
	go func() {
		for {
			select {
			case <-p.done:
				return
			case <-p.ticker.Chan():
				p.exportMetrics(ctx)
			}
		}
	}()

	return nil
}

// Shutdown implements the component.Component interface.
func (p *connectorImp) Shutdown(context.Context) error {
	p.shutdownOnce.Do(func() {
		p.logger.Info("Shutting down spanmetrics connector")
		if p.started {
			p.logger.Info("Stopping ticker")
			p.ticker.Stop()
			p.done <- struct{}{}
			p.started = false
		}
	})
	return nil
}

// Capabilities implements the consumer interface.
func (*connectorImp) Capabilities() consumer.Capabilities {
	return consumer.Capabilities{MutatesData: false}
}

// ConsumeTraces implements the consumer.Traces interface.
// It aggregates the trace data to generate metrics.
func (p *connectorImp) ConsumeTraces(_ context.Context, traces ptrace.Traces) error {
	p.lock.Lock()
	p.aggregateMetrics(traces)
	p.lock.Unlock()
	return nil
}

func (p *connectorImp) exportMetrics(ctx context.Context) {
	p.lock.Lock()

	m := p.buildMetrics()
	p.resetState()

	// This component no longer needs to read the metrics once built, so it is safe to unlock.
	p.lock.Unlock()

	if err := p.metricsConsumer.ConsumeMetrics(ctx, m); err != nil {
		p.logger.Error("Failed ConsumeMetrics", zap.Error(err))
		return
	}
}

// buildMetrics collects the computed raw metrics data and builds OTLP metrics.
func (p *connectorImp) buildMetrics() pmetric.Metrics {
	m := pmetric.NewMetrics()
	timestamp := pcommon.NewTimestampFromTime(p.clock.Now())
	previousFlushTimestamp := p.lastFlushTimestamp
	// advance on all ticks, even empty.
	p.lastFlushTimestamp = timestamp

	p.resourceMetrics.ForEach(func(rk resourceKey, rawMetrics *resourceMetrics) {
		rm := m.ResourceMetrics().AppendEmpty()
		if !metadata.ConnectorSpanmetricsExcludeResourceMetricsFeatureGate.IsEnabled() || p.config.AddResourceAttributes {
			rawMetrics.attributes.CopyTo(rm.Resource().Attributes())
		}

		sm := rm.ScopeMetrics().AppendEmpty()
		sm.Scope().SetName("spanmetricsconnector")

		/**
		 * To represent an uninterrupted stream of metrics as per the spec, the (StartTimestamp, Timestamp)'s of successive data points should be:
		 * - For cumulative metrics: (T1, T2), (T1, T3), (T1, T4) ...
		 * - For delta metrics: (T1, T2), (T2, T3), (T3, T4) ...
		 */
		aggregationTemporality := p.config.GetAggregationTemporality()
		usePreviousFlush := aggregationTemporality == pmetric.AggregationTemporalityDelta &&
			p.config.GetDeltaStartTime() == deltaStartTimePreviousFlush

		var deltaMetricKeys map[metrics.Key]bool
		if aggregationTemporality == pmetric.AggregationTemporalityDelta && !usePreviousFlush {
			deltaMetricKeys = make(map[metrics.Key]bool)
		}

		timeStampGenerator := func(mk metrics.Key, startTime pcommon.Timestamp) pcommon.Timestamp {
			if aggregationTemporality == pmetric.AggregationTemporalityDelta {
				if usePreviousFlush {
					if previousFlushTimestamp != 0 {
						return previousFlushTimestamp
					}
					return startTime // first flush: no previous tick yet
				}
				if lastTimestamp, ok := p.lastDeltaTimestamps.Get(deltaMetricKey{resource: rk, metric: mk}); ok {
					startTime = lastTimestamp
				}
				// Collect lastDeltaTimestamps keys that need to be updated. Metrics can share the same key, so defer the update.
				deltaMetricKeys[mk] = true
			}
			return startTime
		}

		metricsNamespace := p.config.Namespace
		if metadata.ConnectorSpanmetricsLegacyMetricNamesFeatureGate.IsEnabled() && metricsNamespace == DefaultNamespace {
			metricsNamespace = ""
		}

		sums := rawMetrics.sums
		metric := sm.Metrics().AppendEmpty()
		metric.SetName(buildMetricName(metricsNamespace, metricNameCalls))
		sums.BuildMetrics(metric, timestamp, timeStampGenerator, aggregationTemporality)

		if !p.config.Histogram.Disable {
			histograms := rawMetrics.histograms
			metric = sm.Metrics().AppendEmpty()
			metric.SetName(buildMetricName(metricsNamespace, metricNameDuration))
			metric.SetUnit(p.config.Histogram.Unit.String())
			histograms.BuildMetrics(metric, timestamp, timeStampGenerator, aggregationTemporality)
		}

		events := rawMetrics.events
		if p.events.Enabled {
			metric = sm.Metrics().AppendEmpty()
			metric.SetName(buildMetricName(metricsNamespace, metricNameEvents))
			events.BuildMetrics(metric, timestamp, timeStampGenerator, aggregationTemporality)
		}

		if p.selfTime && rawMetrics.selfTimeHistograms != nil {
			metric = sm.Metrics().AppendEmpty()
			metric.SetName(buildMetricName(metricsNamespace, metricNameSelfTime))
			metric.SetUnit(p.config.Histogram.Unit.String())
			rawMetrics.selfTimeHistograms.BuildMetrics(metric, timestamp, timeStampGenerator, p.config.GetAggregationTemporality())
		}

		for mk := range deltaMetricKeys {
			// For delta metrics, cache the current data point's timestamp, which will be the start timestamp for the next data points in the series
			p.lastDeltaTimestamps.Add(deltaMetricKey{resource: rk, metric: mk}, timestamp)
		}
	})

	return m
}

func (p *connectorImp) resetState() {
	// If delta metrics, reset accumulated data
	if p.config.GetAggregationTemporality() == pmetric.AggregationTemporalityDelta {
		p.resourceMetrics.Purge()
	} else {
		p.resourceMetrics.RemoveEvictedItems()

		// If none of these features are enabled then we can skip the remaining operations.
		// Enabling either of these features requires to go over resource metrics and do operation on each.
		if p.config.Histogram.Disable && p.config.MetricsExpiration == 0 && p.config.SeriesExpiration == 0 && !p.config.Exemplars.Enabled {
			return
		}

		now := p.clock.Now()
		p.resourceMetrics.ForEach(func(k resourceKey, m *resourceMetrics) {
			// Exemplars are only relevant to this batch of traces, so must be cleared within the lock
			if p.config.Exemplars.Enabled {
				m.sums.ClearExemplars()
				m.events.ClearExemplars()
				if !p.config.Histogram.Disable {
					m.histograms.ClearExemplars()
				}
				if p.selfTime && m.selfTimeHistograms != nil {
					m.selfTimeHistograms.ClearExemplars()
				}
			}

			if p.config.SeriesExpiration > 0 {
				m.sums.ExpireSeries(p.config.SeriesExpiration, now)
				m.events.ExpireSeries(p.config.SeriesExpiration, now)
				if !p.config.Histogram.Disable {
					m.histograms.ExpireSeries(p.config.SeriesExpiration, now)
				}
				if p.selfTime && m.selfTimeHistograms != nil {
					m.selfTimeHistograms.ExpireSeries(p.config.SeriesExpiration, now)
				}
			}

			// If metrics expiration is configured, remove metrics that haven't been seen for longer than the expiration period.
			if p.config.MetricsExpiration > 0 {
				if now.Sub(m.lastSeen) >= p.config.MetricsExpiration {
					p.resourceMetrics.Remove(k)
				}
			}
		})
	}
}

// aggregateMetrics aggregates the raw metrics from the input trace data.
//
// Metrics are grouped by resource attributes.
// Each metric is identified by a key that is built from the service name
// and span metadata such as name, kind, status_code and any additional
// dimensions the user has configured.
func (p *connectorImp) aggregateMetrics(traces ptrace.Traces) {
	startTimestamp := pcommon.NewTimestampFromTime(p.clock.Now())
	lastSeen := p.clock.Now()

	// Local cache for adjusted count - no synchronization needed.
	// Consecutive spans from the same trace share identical tracestates.
	adjustedCountCache := metrics.NewAdjustedCountCache()

	var selfTimeBySpanID map[pcommon.SpanID]int64
	if p.selfTime {
		selfTimeBySpanID = computeSelfTimeBySpanID(traces)
	}

	for i := 0; i < traces.ResourceSpans().Len(); i++ {
		rspans := traces.ResourceSpans().At(i)
		resourceAttr := rspans.Resource().Attributes()
		serviceAttr, ok := resourceAttr.Get(string(conventions.ServiceNameKey))
		if !ok {
			continue
		}

		rm := p.getOrCreateResourceMetrics(resourceAttr)
		sums := rm.sums
		histograms := rm.histograms
		selfTimeHistograms := rm.selfTimeHistograms
		events := rm.events

		unitDivider := unitDivider(p.config.Histogram.Unit)
		serviceName := serviceAttr.Str()
		ilsSlice := rspans.ScopeSpans()
		for j := 0; j < ilsSlice.Len(); j++ {
			ils := ilsSlice.At(j)
			spans := ils.Spans()
			for k := 0; k < spans.Len(); k++ {
				span := spans.At(k)
				// Protect against end timestamps before start timestamps. Assume 0 duration.
				duration := float64(0)
				startTime := span.StartTimestamp()
				endTime := span.EndTimestamp()
				if endTime > startTime {
					duration = float64(endTime-startTime) / float64(unitDivider)
				}

				adjustedCount, isAdjusted := metrics.GetStochasticAdjustedCountWithCache(&span, &adjustedCountCache)
				key := p.buildKey(serviceName, span, p.dimensions, p.callsDimensions, resourceAttr, nil, isAdjusted)
				attributesFun := func() pcommon.Map {
					return p.buildAttributes(serviceName, span, resourceAttr, nil, p.dimensions, p.callsDimensions, ils.Scope(), isAdjusted)
				}

				// aggregate sums metrics
				s, limitReached := sums.GetOrCreate(key, attributesFun, startTimestamp, lastSeen)
				if !limitReached && p.config.Exemplars.Enabled && !span.TraceID().IsEmpty() {
					s.AddExemplar(span.TraceID(), span.SpanID(), duration)
				}

				s.Add(adjustedCount)

				// aggregate histogram metrics
				if !p.config.Histogram.Disable {
					// Reuse the calls key/attributes when neither metric has metric-specific dimensions.
					durationKey := key
					durationAttributesFun := attributesFun
					if !p.callsDimensions.empty() || !p.durationDimensions.empty() {
						durationKey = p.buildKey(serviceName, span, p.dimensions, p.durationDimensions, resourceAttr, nil, isAdjusted)
						durationAttributesFun = func() pcommon.Map {
							return p.buildAttributes(serviceName, span, resourceAttr, nil, p.dimensions, p.durationDimensions, ils.Scope(), isAdjusted)
						}
					}
					h, durationLimitReached := histograms.GetOrCreate(durationKey, durationAttributesFun, startTimestamp, lastSeen)
					if !durationLimitReached && p.config.Exemplars.Enabled && !span.TraceID().IsEmpty() {
						p.addExemplar(span, duration, h)
					}
					h.ObserveN(duration, adjustedCount)
				}

				// Exclusive time computed from the parent-child tree of the
				// consumed batch. Requires complete traces in the batch.
				if p.selfTime && selfTimeHistograms != nil {
					if selfTimeNS, ok := selfTimeBySpanID[span.SpanID()]; ok {
						selfTime := float64(selfTimeNS) / float64(unitDivider)
						selfTimeKey := p.buildKey(serviceName, span, p.dimensions, p.durationDimensions, resourceAttr, nil, isAdjusted)
						attributesFun = func() pcommon.Map {
							return p.buildAttributes(serviceName, span, resourceAttr, nil, p.dimensions, p.durationDimensions, ils.Scope(), isAdjusted)
						}
						h, selfTimeLimitReached := selfTimeHistograms.GetOrCreate(selfTimeKey, attributesFun, startTimestamp, lastSeen)
						if !selfTimeLimitReached && p.config.Exemplars.Enabled && !span.TraceID().IsEmpty() {
							p.addExemplar(span, selfTime, h)
						}
						h.ObserveN(selfTime, adjustedCount)
					}
				}

				// aggregate events metrics
				if p.events.Enabled {
					for l := 0; l < span.Events().Len(); l++ {
						event := span.Events().At(l)
						eventAttrs := event.Attributes()
						eKey := p.buildKey(serviceName, span, p.dimensions, p.eDimensions, resourceAttr, &eventAttrs, isAdjusted)
						attributesFun = func() pcommon.Map {
							ea := event.Attributes()
							return p.buildAttributes(serviceName, span, resourceAttr, &ea, p.dimensions, p.eDimensions, ils.Scope(), isAdjusted)
						}
						e, eventLimitReached := events.GetOrCreate(eKey, attributesFun, startTimestamp, lastSeen)
						if !eventLimitReached && p.config.Exemplars.Enabled && !span.TraceID().IsEmpty() {
							e.AddExemplar(span.TraceID(), span.SpanID(), duration)
						}
						e.Add(adjustedCount)
					}
				}
			}
		}
	}
}

func (p *connectorImp) addExemplar(span ptrace.Span, duration float64, h metrics.Histogram) {
	if !p.config.Exemplars.Enabled {
		return
	}
	if span.TraceID().IsEmpty() {
		return
	}

	h.AddExemplar(span.TraceID(), span.SpanID(), duration)
}

type resourceKey [16]byte

func (p *connectorImp) createResourceKey(attr pcommon.Map) resourceKey {
	if len(p.resourceMetricsKeyAttributes) == 0 {
		return xhash.MapHash(attr)
	}
	m := pcommon.NewMap()
	m.EnsureCapacity(len(p.resourceMetricsKeyAttributes))
	for k := range p.resourceMetricsKeyAttributes {
		if v, ok := attr.Get(k); ok {
			v.CopyTo(m.PutEmpty(k))
		}
	}
	return xhash.MapHash(m)
}

func (p *connectorImp) getOrCreateResourceMetrics(attr pcommon.Map) *resourceMetrics {
	key := p.createResourceKey(attr)
	v, ok := p.resourceMetrics.Get(key)
	if !ok {
		v = &resourceMetrics{
			histograms:         initHistogramMetrics(p.config),
			selfTimeHistograms: initSelfTimeHistogramMetrics(p.config),
			sums:               metrics.NewSumMetrics(p.config.Exemplars.MaxPerDataPoint, p.config.AggregationCardinalityLimit),
			events:             metrics.NewSumMetrics(p.config.Exemplars.MaxPerDataPoint, p.config.AggregationCardinalityLimit),
			attributes:         attr,
		}
		p.resourceMetrics.Add(key, v)
	}

	// If expiration is enabled, track the last seen time.
	if p.config.MetricsExpiration > 0 {
		v.lastSeen = p.clock.Now()
	}

	return v
}

func (p *connectorImp) buildAttributes(
	serviceName string,
	span ptrace.Span,
	resourceAttrs pcommon.Map,
	eventAttrs *pcommon.Map,
	dimensions dimensionList,
	optionalDims dimensionList,
	instrumentationScope pcommon.InstrumentationScope,
	isAdjustedCount bool,
) pcommon.Map {
	attr := pcommon.NewMap()
	capacity := 5 + len(dimensions.nameDimensions) + len(optionalDims.nameDimensions)
	if p.config.EnableMetricsSamplingMethod {
		capacity++
	}
	attr.EnsureCapacity(capacity)
	if !slices.Contains(p.config.ExcludeDimensions, serviceNameKey) {
		attr.PutStr(serviceNameKey, serviceName)
	}
	if !slices.Contains(p.config.ExcludeDimensions, spanNameKey) {
		attr.PutStr(spanNameKey, span.Name())
	}
	if !slices.Contains(p.config.ExcludeDimensions, spanKindKey) {
		attr.PutStr(spanKindKey, traceutil.SpanKindStr(span.Kind()))
	}
	if metadata.SpanmetricsStatusCodeConventionUseOtelPrefixFeatureGate.IsEnabled() {
		if !slices.Contains(p.config.ExcludeDimensions, otelStatusCodeKey) {
			if span.Status().Code() == ptrace.StatusCodeError {
				attr.PutStr(otelStatusCodeKey, "ERROR")
			} else if span.Status().Code() == ptrace.StatusCodeOk {
				attr.PutStr(otelStatusCodeKey, "OK")
			}
		}
	} else {
		if !slices.Contains(p.config.ExcludeDimensions, statusCodeKey) {
			attr.PutStr(statusCodeKey, traceutil.StatusCodeStr(span.Status().Code()))
		}
	}
	if metadata.ConnectorSpanmetricsIncludeCollectorInstanceIDFeatureGate.IsEnabled() {
		if !slices.Contains(p.config.ExcludeDimensions, collectorInstanceKey) {
			attr.PutStr(collectorInstanceKey, p.instanceID)
		}
	}

	if slices.Contains(p.config.IncludeInstrumentationScope, instrumentationScope.Name()) && instrumentationScope.Name() != "" {
		attr.PutStr(instrumentationScopeNameKey, instrumentationScope.Name())
		if instrumentationScope.Version() != "" {
			attr.PutStr(instrumentationScopeVersionKey, instrumentationScope.Version())
		}
	}

	if p.config.EnableMetricsSamplingMethod {
		if isAdjustedCount {
			attr.PutStr(metricAttrSamplingMethod, "extrapolated")
		} else {
			attr.PutStr(metricAttrSamplingMethod, "counted")
		}
	}

	addResourceAttributes(&attr, dimensions, span, resourceAttrs, eventAttrs)
	addResourceAttributes(&attr, optionalDims, span, resourceAttrs, eventAttrs)

	return attr
}

func sortedKeys(attrs pcommon.Map) []string {
	keys := make([]string, 0, attrs.Len())
	for n := range attrs.All() {
		keys = append(keys, n)
	}
	slices.Sort(keys)
	return keys
}

// matchDimensions iterates over span, optional event, and resource attributes, applying
// function f if the attribute matches any of dimension's name or glob expression.
// Precedence is span attributes, then event attributes (when provided), then resource attributes.
// Glob matches are visited in sorted name order across the merged event and resource attribute
// names so the resulting metric key is stable regardless of where each attribute came from.
func matchDimensions(dimensions dimensionList, span ptrace.Span, resourceAttrs pcommon.Map, eventAttrs *pcommon.Map, f func(string, pcommon.Value)) {
	spanAttrs := span.Attributes()
	for _, d := range dimensions.nameDimensions {
		var v pcommon.Value
		var ok bool
		if eventAttrs != nil {
			v, ok = utilattri.GetDimensionValue(d, spanAttrs, *eventAttrs, resourceAttrs)
		} else {
			v, ok = utilattri.GetDimensionValue(d, spanAttrs, resourceAttrs)
		}
		if ok {
			f(d.Name, v)
		}
	}

	if len(dimensions.globDimensions) == 0 {
		return
	}
	for _, n := range sortedKeys(spanAttrs) {
		for _, g := range dimensions.globDimensions {
			if g.Match(n) {
				v, _ := spanAttrs.Get(n)
				f(n, v)
				break
			}
		}
	}
	if eventAttrs == nil {
		for _, n := range sortedKeys(resourceAttrs) {
			if _, ok := spanAttrs.Get(n); ok {
				continue
			}
			for _, g := range dimensions.globDimensions {
				if g.Match(n) {
					v, _ := resourceAttrs.Get(n)
					f(n, v)
					break
				}
			}
		}
		return
	}

	// Walk the sorted event and resource attribute names as a single merged, deduplicated
	// sequence so the visiting order (and therefore the metric key) only depends on the final
	// attribute set, not on which names the event happens to repeat from the resource.
	// Event attributes take precedence over resource attributes for the same name.
	eventKeys := sortedKeys(*eventAttrs)
	resourceKeys := sortedKeys(resourceAttrs)
	ei, ri := 0, 0
	for ei < len(eventKeys) || ri < len(resourceKeys) {
		var n string
		var attrs pcommon.Map
		switch {
		case ri >= len(resourceKeys) || (ei < len(eventKeys) && eventKeys[ei] < resourceKeys[ri]):
			n, attrs = eventKeys[ei], *eventAttrs
			ei++
		case ei >= len(eventKeys) || resourceKeys[ri] < eventKeys[ei]:
			n, attrs = resourceKeys[ri], resourceAttrs
			ri++
		default: // same name in both: the event value wins.
			n, attrs = eventKeys[ei], *eventAttrs
			ei++
			ri++
		}
		if _, ok := spanAttrs.Get(n); ok {
			continue
		}
		for _, g := range dimensions.globDimensions {
			if g.Match(n) {
				v, _ := attrs.Get(n)
				f(n, v)
				break
			}
		}
	}
}

func addResourceAttributes(attrs *pcommon.Map, dimensions dimensionList, span ptrace.Span, resourceAttrs pcommon.Map, eventAttrs *pcommon.Map) {
	matchDimensions(dimensions, span, resourceAttrs, eventAttrs, func(n string, v pcommon.Value) {
		v.CopyTo(attrs.PutEmpty(n))
	})
}

func concatDimensionValue(dest *bytes.Buffer, value string, prefixSep bool) {
	if prefixSep {
		dest.WriteString(metricKeySeparator)
	}
	dest.WriteString(value)
}

// buildKey builds the metric key from the service name and span metadata such as name, kind, status_code and
// will attempt to add any additional dimensions the user has configured that match the span's attributes
// or resource/event attributes. If the dimension exists in both, the span's attributes, being the most specific, takes precedence.
// When eventAttrs is non-nil, event attributes override resource attributes for the same key.
//
// When enable_metrics_sampling_method is true, the sampling method (extrapolated or counted) is included in the key
// so that spans with different tracestate produce distinct metrics.
//
// The metric key is a simple concatenation of dimension values, delimited by a null character.
func (p *connectorImp) buildKey(serviceName string, span ptrace.Span, dimensions, optionalDims dimensionList, resourceAttrs pcommon.Map, eventAttrs *pcommon.Map, isAdjusted bool) metrics.Key {
	p.keyBuf.Reset()

	if !slices.Contains(p.config.ExcludeDimensions, serviceNameKey) {
		concatDimensionValue(p.keyBuf, serviceName, false)
	}
	if !slices.Contains(p.config.ExcludeDimensions, spanNameKey) {
		concatDimensionValue(p.keyBuf, span.Name(), true)
	}
	if !slices.Contains(p.config.ExcludeDimensions, spanKindKey) {
		concatDimensionValue(p.keyBuf, traceutil.SpanKindStr(span.Kind()), true)
	}
	if metadata.SpanmetricsStatusCodeConventionUseOtelPrefixFeatureGate.IsEnabled() {
		if !slices.Contains(p.config.ExcludeDimensions, otelStatusCodeKey) {
			concatDimensionValue(p.keyBuf, traceutil.StatusCodeStr(span.Status().Code()), true)
		}
	} else {
		if !slices.Contains(p.config.ExcludeDimensions, statusCodeKey) {
			concatDimensionValue(p.keyBuf, traceutil.StatusCodeStr(span.Status().Code()), true)
		}
	}

	matchDimensions(dimensions, span, resourceAttrs, eventAttrs, func(n string, v pcommon.Value) {
		concatDimensionValue(p.keyBuf, n+":"+v.AsString(), true)
	})
	matchDimensions(optionalDims, span, resourceAttrs, eventAttrs, func(n string, v pcommon.Value) {
		concatDimensionValue(p.keyBuf, n+":"+v.AsString(), true)
	})

	if p.config.EnableMetricsSamplingMethod {
		if isAdjusted {
			concatDimensionValue(p.keyBuf, "extrapolated", true)
		} else {
			concatDimensionValue(p.keyBuf, "counted", true)
		}
	}

	return metrics.Key(p.keyBuf.String())
}

// buildMetricName builds the namespace prefix for the metric name.
func buildMetricName(namespace, name string) string {
	if namespace != "" {
		return namespace + "." + name
	}
	return name
}
