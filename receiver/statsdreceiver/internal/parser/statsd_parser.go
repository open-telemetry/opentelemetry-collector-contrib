// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package parser // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/statsdreceiver/internal/parser"

import (
	"errors"
	"fmt"
	"math"
	"net"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"go.opentelemetry.io/collector/client"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/otel/attribute"
	conventions "go.opentelemetry.io/otel/semconv/v1.45.0"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/expohisto/structure"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/statsdreceiver/protocol"
)

var (
	errEmptyMetricName  = errors.New("empty metric name")
	errEmptyMetricValue = errors.New("empty metric value")
)

type MetricType string // From the statsd line e.g., "c", "g", "h"

const (
	tagMetricType = "metric_type"

	CounterType      MetricType = "c"
	GaugeType        MetricType = "g"
	HistogramType    MetricType = "h"
	TimingType       MetricType = "ms"
	DistributionType MetricType = "d"

	receiverName = "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/statsdreceiver"
)

type ObserverCategory struct {
	method                protocol.ObserverType
	histogramConfig       structure.Config
	explicitBucketConfigs []explicitBucketConfig
	summaryPercentiles    []float64
}

var defaultObserverCategory = ObserverCategory{
	method: protocol.DefaultObserverType,
}

// StatsDParser supports the Parse method for parsing StatsD messages with Tags.
type StatsDParser struct {
	instrumentsByAddress    map[netAddr]*instruments
	enableMetricType        bool
	enableSimpleTags        bool
	isMonotonicCounter      bool
	enableIPOnlyAggregation bool
	ignoreHost              bool
	counterType             protocol.CounterType
	timerEvents             ObserverCategory
	histogramEvents         ObserverCategory
	lastIntervalTime        time.Time
	BuildInfo               component.BuildInfo
}

type instruments struct {
	addr                   net.Addr
	gauges                 map[statsDMetricDescription]pmetric.ScopeMetrics
	counters               map[statsDMetricDescription]pmetric.ScopeMetrics
	summaries              map[statsDMetricDescription]summaryMetric
	histograms             map[statsDMetricDescription]histogramMetric
	timersAndDistributions []pmetric.ScopeMetrics
}

func newInstruments(addr net.Addr) *instruments {
	return &instruments{
		addr:       addr,
		gauges:     make(map[statsDMetricDescription]pmetric.ScopeMetrics),
		counters:   make(map[statsDMetricDescription]pmetric.ScopeMetrics),
		summaries:  make(map[statsDMetricDescription]summaryMetric),
		histograms: make(map[statsDMetricDescription]histogramMetric),
	}
}

type sampleValue struct {
	value float64
	count float64
}

type summaryMetric struct {
	points      []float64
	weights     []float64
	percentiles []float64
}

type histogramStructure = structure.Histogram[float64]

type explicitBucketConfig struct {
	re      *regexp.Regexp
	buckets []float64
}

type explicitBucket struct {
	_         struct{}
	bucketMap map[float64]int
	buckets   []float64
	count     uint64
	infCount  uint64
	sum       float64
	min       float64
	max       float64
}

// Init retrieves ascendingly sorted unique buckets
func (e *explicitBucket) Init(buckets []float64) {
	e.count = 0
	e.sum = 0
	e.min = math.Inf(-1)
	e.max = math.Inf(+1)
	e.bucketMap = make(map[float64]int, len(buckets))
	for _, bucket := range buckets {
		e.bucketMap[bucket] = 0
	}

	e.buckets = buckets
}

func (e *explicitBucket) UpdateByIncr(value float64, count uint64) {
	if count == 0 {
		return
	}
	e.sum += value * float64(count)
	e.count += count

	if e.count == count {
		e.min = value
		e.max = value
	} else {
		if value < e.min {
			e.min = value
		}
		if value > e.max {
			e.max = value
		}
	}
	isBucketFound := false
	for _, bucket := range e.buckets {
		if value <= bucket {
			e.bucketMap[bucket] += int(count)
			isBucketFound = true
			break
		}
	}
	if !isBucketFound {
		e.infCount += count
	}
}

type histogramMetric struct {
	agg            *histogramStructure
	explicitBucket *explicitBucket
}

type statsDMetric struct {
	description statsDMetricDescription
	asFloat     float64
	values      []multiValue
	addition    bool
	unit        string
	sampleRate  float64
	timestamp   uint64
}

// multiValue keeps its own sign so a relative gauge applies per value, as if each came on its own line.
type multiValue struct {
	value    float64
	addition bool
}

type statsDMetricDescription struct {
	name       string
	metricType MetricType
	attrs      attribute.Set
}

func (t MetricType) FullName() protocol.TypeName {
	switch t {
	case GaugeType:
		return protocol.GaugeTypeName
	case CounterType:
		return protocol.CounterTypeName
	case TimingType:
		return protocol.TimingTypeName
	case HistogramType:
		return protocol.HistogramTypeName
	case DistributionType:
		return protocol.DistributionTypeName
	}
	return protocol.TypeName(fmt.Sprintf("unknown(%s)", t))
}

func (p *StatsDParser) resetState(when time.Time) {
	p.lastIntervalTime = when
	p.instrumentsByAddress = make(map[netAddr]*instruments)
}

func (p *StatsDParser) Initialize(enableMetricType, enableSimpleTags, isMonotonicCounter, enableIPOnlyAggregation, ignoreHost bool, sendTimerHistogram []protocol.TimerHistogramMapping, counterType protocol.CounterType) error {
	p.resetState(timeNowFunc())

	p.histogramEvents = defaultObserverCategory
	p.timerEvents = defaultObserverCategory
	p.enableMetricType = enableMetricType
	p.enableSimpleTags = enableSimpleTags
	p.isMonotonicCounter = isMonotonicCounter
	p.enableIPOnlyAggregation = enableIPOnlyAggregation
	p.ignoreHost = ignoreHost
	p.counterType = counterType

	// Note: validation occurs in ("../".Config).validate()
	for _, eachMap := range sendTimerHistogram {
		switch eachMap.StatsdType {
		case protocol.HistogramTypeName, protocol.DistributionTypeName:
			p.histogramEvents.method = eachMap.ObserverType
			if eachMap.Histogram.ExplicitBuckets != nil {
				p.histogramEvents.explicitBucketConfigs = explicitBucketInitializeRegex(eachMap.Histogram)
			}
			p.histogramEvents.histogramConfig = expoHistogramConfig(eachMap.Histogram)
			p.histogramEvents.summaryPercentiles = eachMap.Summary.Percentiles
		case protocol.TimingTypeName, protocol.TimingAltTypeName:
			p.timerEvents.method = eachMap.ObserverType
			if eachMap.Histogram.ExplicitBuckets != nil {
				p.timerEvents.explicitBucketConfigs = explicitBucketInitializeRegex(eachMap.Histogram)
			}
			p.timerEvents.histogramConfig = expoHistogramConfig(eachMap.Histogram)
			p.timerEvents.summaryPercentiles = eachMap.Summary.Percentiles
		case protocol.CounterTypeName, protocol.GaugeTypeName:
		}
	}
	return nil
}

func explicitBucketInitializeRegex(opts protocol.HistogramConfig) []explicitBucketConfig {
	ebc := make([]explicitBucketConfig, len(opts.ExplicitBuckets))
	for i := range opts.ExplicitBuckets {
		ebc[i] = explicitBucketConfig{
			re:      regexp.MustCompile(opts.ExplicitBuckets[i].MatcherPattern),
			buckets: opts.ExplicitBuckets[i].Buckets,
		}
	}
	return ebc
}

func expoHistogramConfig(opts protocol.HistogramConfig) structure.Config {
	var r []structure.Option
	if opts.MaxSize >= structure.MinSize {
		r = append(r, structure.WithMaxSize(opts.MaxSize))
	}
	return structure.NewConfig(r...)
}

// GetMetrics gets the metrics preparing for flushing and reset the state.
func (p *StatsDParser) GetMetrics() []BatchMetrics {
	batchMetrics := make([]BatchMetrics, 0, len(p.instrumentsByAddress))
	now := timeNowFunc()
	for _, instrument := range p.instrumentsByAddress {
		batch := BatchMetrics{
			Info: client.Info{
				Addr: instrument.addr,
			},
			Metrics: pmetric.NewMetrics(),
		}
		rm := batch.Metrics.ResourceMetrics().AppendEmpty()
		for _, metric := range instrument.gauges {
			p.copyMetricAndScope(rm, metric)
		}

		for _, metric := range instrument.timersAndDistributions {
			p.copyMetricAndScope(rm, metric)
		}

		for _, metric := range instrument.counters {
			setTimestampsForCounterMetric(metric, p.lastIntervalTime, now)
			p.copyMetricAndScope(rm, metric)
		}

		for desc, summaryMetric := range instrument.summaries {
			ilm := rm.ScopeMetrics().AppendEmpty()
			p.setVersionAndNameScope(ilm.Scope())
			percentiles := summaryMetric.percentiles
			if len(summaryMetric.percentiles) == 0 {
				percentiles = statsDDefaultPercentiles
			}
			buildSummaryMetric(
				desc,
				summaryMetric,
				p.lastIntervalTime,
				now,
				percentiles,
				ilm,
			)
		}

		for desc, histogramMetric := range instrument.histograms {
			ilm := rm.ScopeMetrics().AppendEmpty()
			p.setVersionAndNameScope(ilm.Scope())

			buildHistogramMetric(
				desc,
				histogramMetric,
				p.lastIntervalTime,
				now,
				ilm,
			)
		}

		batchMetrics = append(batchMetrics, batch)
	}
	p.resetState(now)
	return batchMetrics
}

func (p *StatsDParser) copyMetricAndScope(rm pmetric.ResourceMetrics, metric pmetric.ScopeMetrics) {
	ilm := rm.ScopeMetrics().AppendEmpty()
	metric.CopyTo(ilm)
	p.setVersionAndNameScope(ilm.Scope())
}

func (p *StatsDParser) setVersionAndNameScope(ilm pcommon.InstrumentationScope) {
	ilm.SetVersion(p.BuildInfo.Version)
	ilm.SetName(receiverName)
}

var timeNowFunc = time.Now

func (p *StatsDParser) observerCategoryFor(t MetricType) ObserverCategory {
	switch t {
	case HistogramType, DistributionType:
		return p.histogramEvents
	case TimingType:
		return p.timerEvents
	case CounterType, GaugeType:
	}
	return defaultObserverCategory
}

// Aggregate for each metric line.
func (p *StatsDParser) Aggregate(line string, addr net.Addr) error {
	parsedMetric, err := parseMessageToMetric(line, p.enableMetricType, p.enableSimpleTags)
	if err != nil {
		return err
	}

	if len(parsedMetric.values) == 0 {
		if err := validateValue(parsedMetric.description.name, parsedMetric.asFloat); err != nil {
			return err
		}
		single := [1]multiValue{{value: parsedMetric.asFloat, addition: parsedMetric.addition}}
		parsedMetric.values = single[:]
		p.aggregateMetric(parsedMetric, p.instrumentsFor(addr))
		return nil
	}

	// Validate every value first so a bad value never leaves the line partially aggregated.
	for _, v := range parsedMetric.values {
		if err := validateValue(parsedMetric.description.name, v.value); err != nil {
			return err
		}
	}
	p.aggregateMetric(parsedMetric, p.instrumentsFor(addr))
	return nil
}

func (p *StatsDParser) instrumentsFor(addr net.Addr) *instruments {
	addrKey := newNetAddr(addr)
	if p.ignoreHost {
		addrKey = netAddr{}
	} else if p.enableIPOnlyAggregation {
		addrKey = newIPOnlyNetAddr(addr)
	}

	instrument, ok := p.instrumentsByAddress[addrKey]
	if !ok {
		instrument = newInstruments(addr)
		p.instrumentsByAddress[addrKey] = instrument
	}
	return instrument
}

// validateValue discards NaN and infinite values for all metric types.
func validateValue(name string, v float64) error {
	if math.IsNaN(v) {
		return fmt.Errorf("discarding metric %q: invalid NaN value", name)
	}
	if math.IsInf(v, 0) {
		return fmt.Errorf("discarding metric %q: invalid infinite value", name)
	}
	return nil
}

func (p *StatsDParser) aggregateMetric(parsedMetric statsDMetric, instrument *instruments) {
	values := parsedMetric.values
	switch parsedMetric.description.metricType {
	case GaugeType:
		now := timeNowFunc()
		metrics, ok := instrument.gauges[parsedMetric.description]
		if !ok {
			parsedMetric.asFloat = values[0].value
			parsedMetric.addition = values[0].addition
			metrics = buildGaugeMetric(parsedMetric, now)
			instrument.gauges[parsedMetric.description] = metrics
			values = values[1:]
		}
		if len(values) == 0 {
			return
		}
		point := metrics.Metrics().At(0).Gauge().DataPoints().At(0)
		ts := pcommon.NewTimestampFromTime(now)
		for _, v := range values {
			parsedMetric.asFloat = v.value
			parsedMetric.addition = v.addition
			if v.addition {
				point.SetDoubleValue(point.DoubleValue() + parsedMetric.gaugeValue())
			} else {
				point.SetDoubleValue(parsedMetric.gaugeValue())
				point.SetTimestamp(ts)
			}
		}

	case CounterType:
		metrics, ok := instrument.counters[parsedMetric.description]
		if !ok {
			parsedMetric.asFloat = values[0].value
			parsedMetric.addition = values[0].addition
			metrics = buildCounterMetric(parsedMetric, p.isMonotonicCounter, p.counterType)
			instrument.counters[parsedMetric.description] = metrics
			values = values[1:]
		}
		if len(values) == 0 {
			return
		}
		point := metrics.Metrics().At(0).Sum().DataPoints().At(0)
		for _, v := range values {
			parsedMetric.asFloat = v.value
			aggregateCounterValue(point, parsedMetric.counterValue(), p.counterType)
		}

	case TimingType, HistogramType, DistributionType:
		category := p.observerCategoryFor(parsedMetric.description.metricType)
		switch category.method {
		case protocol.GaugeObserver:
			now := timeNowFunc()
			parsedMetric.asFloat = values[0].value
			parsedMetric.addition = values[0].addition
			base := buildGaugeMetric(parsedMetric, now)
			instrument.timersAndDistributions = append(instrument.timersAndDistributions, base)
			baseAttrs := base.Metrics().At(0).Gauge().DataPoints().At(0).Attributes()
			ts := pcommon.NewTimestampFromTime(now)
			for _, v := range values[1:] {
				parsedMetric.asFloat = v.value
				parsedMetric.addition = v.addition
				sm := pmetric.NewScopeMetrics()
				metric := sm.Metrics().AppendEmpty()
				metric.SetName(parsedMetric.description.name)
				dp := metric.SetEmptyGauge().DataPoints().AppendEmpty()
				dp.SetDoubleValue(parsedMetric.gaugeValue())
				dp.SetTimestamp(ts)
				baseAttrs.CopyTo(dp.Attributes())
				instrument.timersAndDistributions = append(instrument.timersAndDistributions, sm)
			}
		case protocol.SummaryObserver:
			existing, ok := instrument.summaries[parsedMetric.description]
			if !ok {
				existing = summaryMetric{
					points:      make([]float64, 0, len(values)),
					weights:     make([]float64, 0, len(values)),
					percentiles: category.summaryPercentiles,
				}
			}
			for _, v := range values {
				parsedMetric.asFloat = v.value
				raw := parsedMetric.sampleValue()
				existing.points = append(existing.points, raw.value)
				existing.weights = append(existing.weights, raw.count)
			}
			instrument.summaries[parsedMetric.description] = existing
		case protocol.HistogramObserver:
			var agg *histogramStructure
			var eb *explicitBucket

			if existing, ok := instrument.histograms[parsedMetric.description]; ok {
				if existing.explicitBucket != nil {
					eb = existing.explicitBucket
				} else {
					agg = existing.agg
				}
			} else {
				var matchedConfig *explicitBucketConfig
				if category.explicitBucketConfigs != nil {
					for _, config := range category.explicitBucketConfigs {
						if config.re.MatchString(parsedMetric.description.name) {
							matchedConfig = &config
							break
						}
					}
				}

				hm := histogramMetric{}
				if matchedConfig != nil {
					eb = new(explicitBucket)
					eb.Init(matchedConfig.buckets)
					hm.explicitBucket = eb
				} else {
					agg = new(histogramStructure)
					agg.Init(category.histogramConfig)
					hm.agg = agg
				}

				instrument.histograms[parsedMetric.description] = hm
			}

			if eb != nil {
				for _, v := range values {
					parsedMetric.asFloat = v.value
					raw := parsedMetric.sampleValue()
					eb.UpdateByIncr(raw.value, uint64(raw.count))
				}
			} else {
				for _, v := range values {
					parsedMetric.asFloat = v.value
					raw := parsedMetric.sampleValue()
					agg.UpdateByIncr(
						raw.value,
						uint64(raw.count), // Note! Rounding float64 to uint64 here.
					)
				}
			}
		case protocol.DisableObserver:
			// No action.
		}
	}
}

func parseMessageToMetric(line string, enableMetricType, enableSimpleTags bool) (statsDMetric, error) {
	if !utf8.ValidString(line) {
		return statsDMetric{}, fmt.Errorf("invalid UTF-8 in metric line: %q", line)
	}

	result := statsDMetric{}

	nameValue, rest, foundName := strings.Cut(line, "|")
	if !foundName {
		return result, fmt.Errorf("invalid message format: %s", line)
	}

	name, valueStr, foundValue := strings.Cut(nameValue, ":")
	if !foundValue {
		return result, fmt.Errorf("invalid <name>:<value> format: %s", nameValue)
	}

	if name == "" {
		return result, errEmptyMetricName
	}
	result.description.name = name
	if valueStr == "" {
		return result, errEmptyMetricValue
	}
	if strings.HasPrefix(valueStr, "-") || strings.HasPrefix(valueStr, "+") {
		result.addition = true
	}

	metricType, additionalParts, _ := strings.Cut(rest, "|")
	inType := MetricType(metricType)
	switch inType {
	case CounterType, GaugeType, HistogramType, TimingType, DistributionType:
		result.description.metricType = inType
	default:
		return result, fmt.Errorf("unsupported metric type: %s", inType)
	}

	var kvsBuf [16]attribute.KeyValue
	kvs := kvsBuf[:0]

	var part string
	part, additionalParts, _ = strings.Cut(additionalParts, "|")
	for ; part != ""; part, additionalParts, _ = strings.Cut(additionalParts, "|") {
		switch {
		case strings.HasPrefix(part, "@"):
			sampleRateStr := strings.TrimPrefix(part, "@")

			f, err := strconv.ParseFloat(sampleRateStr, 64)
			if err != nil {
				return result, fmt.Errorf("parse sample rate: %s", sampleRateStr)
			}

			result.sampleRate = f
		case strings.HasPrefix(part, "#"):
			tagsStr := strings.TrimPrefix(part, "#")

			// handle an empty tag set
			// where the tags part was still sent (some clients do this)
			if tagsStr == "" {
				continue
			}

			var tagSet string
			tagSet, tagsStr, _ = strings.Cut(tagsStr, ",")
			for ; tagSet != "" || tagsStr != ""; tagSet, tagsStr, _ = strings.Cut(tagsStr, ",") {
				if tagSet == "" {
					continue
				}
				k, v, _ := strings.Cut(tagSet, ":")
				if k == "" {
					return result, fmt.Errorf("invalid tag format: %q", tagSet)
				}

				// support both simple tags (w/o value) and dimension tags (w/ value).
				// dogstatsd notably allows simple tags.
				if v == "" && !enableSimpleTags {
					return result, fmt.Errorf("invalid tag format: %q", tagSet)
				}

				kvs = append(kvs, attribute.String(k, v))
			}
		case strings.HasPrefix(part, "c:"):
			// As per DogStatD protocol v1.2:
			// https://docs.datadoghq.com/developers/dogstatsd/datagram_shell/?tab=metrics#dogstatsd-protocol-v12
			containerID := strings.TrimPrefix(part, "c:")

			if containerID != "" {
				kvs = append(kvs, attribute.String(string(conventions.ContainerIDKey), containerID))
			}
		case strings.HasPrefix(part, "T"):
			// As per DogStatD protocol v1.3:
			// https://docs.datadoghq.com/developers/dogstatsd/datagram_shell/?tab=metrics#dogstatsd-protocol-v13
			if inType != CounterType && inType != GaugeType {
				return result, errors.New("only GAUGE and COUNT metrics support a timestamp")
			}

			timestampStr := strings.TrimPrefix(part, "T")
			timestampSeconds, err := strconv.ParseUint(timestampStr, 10, 64)
			if err != nil {
				return result, fmt.Errorf("invalid timestamp: %s", timestampStr)
			}

			result.timestamp = timestampSeconds * 1e9 // Convert seconds to nanoseconds
		case strings.HasPrefix(part, "e:"), strings.HasPrefix(part, "card:"):
			// As per DogStatsD protocol v1.5 (external data) and v1.6 (cardinality):
			// https://docs.datadoghq.com/developers/dogstatsd/datagram_shell/?tab=metrics#dogstatsd-protocol-v15
			// https://docs.datadoghq.com/developers/dogstatsd/datagram_shell/?tab=metrics#dogstatsd-protocol-v16
		default:
			return result, fmt.Errorf("unrecognized message part: %s", part)
		}
	}
	if strings.Contains(valueStr, ":") {
		values, err := parseMultiValue(valueStr)
		if err != nil {
			return result, err
		}
		result.values = values
	} else {
		var err error
		result.asFloat, err = strconv.ParseFloat(valueStr, 64)
		if err != nil {
			return result, fmt.Errorf("parse metric value string: %s", valueStr)
		}
	}

	// add metric_type dimension for all metrics
	if enableMetricType {
		metricType := string(result.description.metricType.FullName())

		kvs = append(kvs, attribute.String(tagMetricType, metricType))
	}

	if len(kvs) != 0 {
		result.description.attrs = attribute.NewSet(kvs...)
	}

	return result, nil
}

// parseMultiValue parses a DogStatsD v1.1 value list such as "1.5:2:3".
// Empty entries are skipped, matching the Datadog Agent.
func parseMultiValue(valueStr string) ([]multiValue, error) {
	values := make([]multiValue, 0, strings.Count(valueStr, ":")+1)
	for part := range strings.SplitSeq(valueStr, ":") {
		if part == "" {
			continue
		}
		f, err := strconv.ParseFloat(part, 64)
		if err != nil {
			return nil, fmt.Errorf("parse metric value string: %s", part)
		}
		values = append(values, multiValue{
			value:    f,
			addition: strings.HasPrefix(part, "-") || strings.HasPrefix(part, "+"),
		})
	}
	if len(values) == 0 {
		return nil, errEmptyMetricValue
	}
	return values, nil
}

type netAddr struct {
	Network string
	String  string
}

func newNetAddr(addr net.Addr) netAddr {
	return netAddr{addr.Network(), addr.String()}
}

func newIPOnlyNetAddr(addr net.Addr) netAddr {
	host, _, err := net.SplitHostPort(addr.String())
	if err != nil {
		// if there is an error, use the original address
		return netAddr{addr.Network(), addr.String()}
	}
	return netAddr{addr.Network(), host}
}
