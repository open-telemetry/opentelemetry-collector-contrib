// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package collection // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/k8sclusterreceiver/internal/collection"

import (
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/pmetric"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/exp/metrics/identity"
)

// series is what is kept of a data point that was emitted, so that it can be marked stale once it
// is no longer emitted.
type series struct {
	resource pcommon.Resource
	// resourceSchemaURL and scopeSchemaURL are kept so that the stale data point is sent in the same
	// resource and scope as the data points it ends.
	resourceSchemaURL string
	scope             pcommon.InstrumentationScope
	scopeSchemaURL    string
	metric            pmetric.Metric
	attributes        pcommon.Map
}

// staleTracker remembers the series that were emitted by the previous collection, so that the series
// that are not emitted by the next one can be marked stale with a data point that has the
// NoRecordedValue flag. Without it the series of an object that is deleted, or whose resource
// attributes change, such as a pod that is scheduled on a node, stay alive on the backend until its
// lookback window runs out, and are counted along with the series that replaces them.
//
// Only gauge and sum metrics are tracked, which are all that this receiver emits.
type staleTracker struct {
	previous map[identity.Stream]series
}

func newStaleTracker() *staleTracker {
	return &staleTracker{previous: map[identity.Stream]series{}}
}

// markStale adds to md a stale data point for every series that was emitted by the previous call and
// is not in md, then remembers the series that are in md for the next call.
func (st *staleTracker) markStale(md pmetric.Metrics, ts pcommon.Timestamp) {
	current := map[identity.Stream]series{}

	rms := md.ResourceMetrics()
	for i := range rms.Len() {
		rm := rms.At(i)
		sms := rm.ScopeMetrics()
		for j := range sms.Len() {
			sm := sms.At(j)
			ms := sm.Metrics()
			for k := range ms.Len() {
				m := ms.At(k)
				metricID := identity.OfResourceMetric(rm.Resource(), sm.Scope(), m)
				forEachDataPointAttributes(m, func(attrs pcommon.Map) {
					id := identity.OfStream(metricID, attributesCarrier{attrs})
					current[id] = series{
						resource:          rm.Resource(),
						resourceSchemaURL: rm.SchemaUrl(),
						scope:             sm.Scope(),
						scopeSchemaURL:    sm.SchemaUrl(),
						metric:            m,
						attributes:        attrs,
					}
				})
			}
		}
	}

	// A series that is still emitted is not stale, and the ones that are not are marked stale once:
	// they are not in current, so they are not remembered for the next call.
	var stale []series
	for id, s := range st.previous {
		if _, ok := current[id]; !ok {
			stale = append(stale, s)
		}
	}
	appendStale(md, stale, ts)

	// Copy what is remembered, since md is handed to the consumer, which may modify it.
	st.previous = make(map[identity.Stream]series, len(current))
	for id, s := range current {
		st.previous[id] = s.clone()
	}
}

// clone returns a copy of s that does not share memory with the metrics it was taken from.
func (s series) clone() series {
	res := pcommon.NewResource()
	s.resource.CopyTo(res)
	scope := pcommon.NewInstrumentationScope()
	s.scope.CopyTo(scope)
	attrs := pcommon.NewMap()
	s.attributes.CopyTo(attrs)

	// Only the definition of the metric is needed, not its data points.
	m := pmetric.NewMetric()
	m.SetName(s.metric.Name())
	m.SetDescription(s.metric.Description())
	m.SetUnit(s.metric.Unit())
	switch s.metric.Type() {
	case pmetric.MetricTypeGauge:
		m.SetEmptyGauge()
	case pmetric.MetricTypeSum:
		sum := m.SetEmptySum()
		sum.SetAggregationTemporality(s.metric.Sum().AggregationTemporality())
		sum.SetIsMonotonic(s.metric.Sum().IsMonotonic())
	case pmetric.MetricTypeEmpty, pmetric.MetricTypeHistogram, pmetric.MetricTypeExponentialHistogram, pmetric.MetricTypeSummary:
	}

	return series{
		resource:          res,
		resourceSchemaURL: s.resourceSchemaURL,
		scope:             scope,
		scopeSchemaURL:    s.scopeSchemaURL,
		metric:            m,
		attributes:        attrs,
	}
}

// appendStale adds to md a data point with the NoRecordedValue flag for each of the series. The series of one
// resource, scope and metric are added together, so a resource that ends is not sent once per metric.
func appendStale(md pmetric.Metrics, stale []series, ts pcommon.Timestamp) {
	type metricKey struct {
		resource identity.Resource
		scope    identity.Scope
		metric   identity.Metric
	}

	resources := map[identity.Resource]pmetric.ScopeMetricsSlice{}
	scopes := map[identity.Scope]pmetric.MetricSlice{}
	metrics := map[metricKey]pmetric.Metric{}

	for _, s := range stale {
		if s.metric.Type() != pmetric.MetricTypeGauge && s.metric.Type() != pmetric.MetricTypeSum {
			continue
		}

		resID := identity.OfResource(s.resource)
		sms, ok := resources[resID]
		if !ok {
			rm := md.ResourceMetrics().AppendEmpty()
			s.resource.CopyTo(rm.Resource())
			rm.SetSchemaUrl(s.resourceSchemaURL)
			sms = rm.ScopeMetrics()
			resources[resID] = sms
		}

		scopeID := identity.OfScope(resID, s.scope)
		ms, ok := scopes[scopeID]
		if !ok {
			sm := sms.AppendEmpty()
			s.scope.CopyTo(sm.Scope())
			sm.SetSchemaUrl(s.scopeSchemaURL)
			ms = sm.Metrics()
			scopes[scopeID] = ms
		}

		key := metricKey{resource: resID, scope: scopeID, metric: identity.OfMetric(scopeID, s.metric)}
		m, ok := metrics[key]
		if !ok {
			m = ms.AppendEmpty()
			m.SetName(s.metric.Name())
			m.SetDescription(s.metric.Description())
			m.SetUnit(s.metric.Unit())
			if s.metric.Type() == pmetric.MetricTypeSum {
				sum := m.SetEmptySum()
				sum.SetAggregationTemporality(s.metric.Sum().AggregationTemporality())
				sum.SetIsMonotonic(s.metric.Sum().IsMonotonic())
			} else {
				m.SetEmptyGauge()
			}
			metrics[key] = m
		}

		var dp pmetric.NumberDataPoint
		if m.Type() == pmetric.MetricTypeSum {
			dp = m.Sum().DataPoints().AppendEmpty()
		} else {
			dp = m.Gauge().DataPoints().AppendEmpty()
		}
		s.attributes.CopyTo(dp.Attributes())
		dp.SetTimestamp(ts)
		dp.SetFlags(dp.Flags().WithNoRecordedValue(true))
	}
}

// forEachDataPointAttributes calls f with the attributes of every data point of the gauge or sum m.
func forEachDataPointAttributes(m pmetric.Metric, f func(pcommon.Map)) {
	switch m.Type() {
	case pmetric.MetricTypeGauge:
		dps := m.Gauge().DataPoints()
		for i := range dps.Len() {
			f(dps.At(i).Attributes())
		}
	case pmetric.MetricTypeSum:
		dps := m.Sum().DataPoints()
		for i := range dps.Len() {
			f(dps.At(i).Attributes())
		}
	case pmetric.MetricTypeEmpty, pmetric.MetricTypeHistogram, pmetric.MetricTypeExponentialHistogram, pmetric.MetricTypeSummary:
	}
}

// attributesCarrier lets the attributes of a data point be used to build its identity.
type attributesCarrier struct{ attrs pcommon.Map }

func (a attributesCarrier) Attributes() pcommon.Map { return a.attrs }
