// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package loadbalancingexporter

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/config/configoptional"
	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/consumer/consumererror"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/exporter"
	"go.opentelemetry.io/collector/exporter/exportertest"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/sdk/metric/metricdata/metricdatatest"

	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/loadbalancingexporter/internal/metadata"
	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/loadbalancingexporter/internal/metadatatest"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/sampling"
)

func TestNewTracesExporter(t *testing.T) {
	for _, tt := range []struct {
		desc   string
		config *Config
		err    error
	}{
		{
			"simple",
			simpleConfig(),
			nil,
		},
		{
			"empty",
			&Config{},
			errNoResolver,
		},
	} {
		t.Run(tt.desc, func(t *testing.T) {
			// test
			_, err := newTracesExporter(exportertest.NewNopSettings(metadata.Type), tt.config)

			// verify
			require.Equal(t, tt.err, err)
		})
	}
}

func TestTracesExporterStart(t *testing.T) {
	for _, tt := range []struct {
		desc string
		te   *traceExporterImp
		err  error
	}{
		{
			"ok",
			func() *traceExporterImp {
				p, _ := newTracesExporter(exportertest.NewNopSettings(metadata.Type), simpleConfig())
				p.loadBalancer.res = &mockResolver{}
				return p
			}(),
			nil,
		},
		{
			"error",
			func() *traceExporterImp {
				ts, tb := getTelemetryAssets(t)
				lb, _ := newLoadBalancer(ts.Logger, simpleConfig(), nil, tb)
				p, _ := newTracesExporter(ts, simpleConfig())

				lb.res = &mockResolver{
					onStart: func(context.Context) error {
						return errors.New("some expected err")
					},
				}
				p.loadBalancer = lb

				return p
			}(),
			errors.New("some expected err"),
		},
	} {
		t.Run(tt.desc, func(t *testing.T) {
			p := tt.te

			// test
			res := p.Start(t.Context(), componenttest.NewNopHost())
			defer func() {
				require.NoError(t, p.Shutdown(t.Context()))
			}()

			// verify
			require.Equal(t, tt.err, res)
		})
	}
}

func TestTracesExporterShutdown(t *testing.T) {
	p, err := newTracesExporter(exportertest.NewNopSettings(metadata.Type), simpleConfig())
	require.NotNil(t, p)
	require.NoError(t, err)

	// test
	res := p.Shutdown(t.Context())

	// verify
	assert.NoError(t, res)
}

func TestConsumeTraces(t *testing.T) {
	ts, tb := getTelemetryAssets(t)
	componentFactory := func(_ context.Context, _ string) (component.Component, error) {
		return newNopMockTracesExporter(), nil
	}
	lb, err := newLoadBalancer(ts.Logger, simpleConfig(), componentFactory, tb)
	require.NotNil(t, lb)
	require.NoError(t, err)

	p, err := newTracesExporter(ts, simpleConfig())
	require.NotNil(t, p)
	require.NoError(t, err)
	assert.Equal(t, traceIDRouting, p.routingKey)

	// pre-load an exporter here, so that we don't use the actual OTLP exporter
	lb.addMissingExporters(t.Context(), []string{"endpoint-1"})
	lb.res = &mockResolver{
		triggerCallbacks: true,
		onResolve: func(_ context.Context) ([]string, error) {
			return []string{"endpoint-1"}, nil
		},
	}
	p.loadBalancer = lb

	err = p.Start(t.Context(), componenttest.NewNopHost())
	require.NoError(t, err)
	defer func() {
		require.NoError(t, p.Shutdown(t.Context()))
	}()

	// test
	res := p.ConsumeTraces(t.Context(), simpleTraces())

	// verify
	assert.NoError(t, res)
}

// TestConsumeTracesByID_MultipleTraceIDs verifies that a single ptrace.Traces carrying
// several trace IDs - interleaved across multiple resources and scopes - is routed so that
// every span lands on the backend selected for its trace ID, with its source resource and
// scope preserved and no spans lost or duplicated.
func TestConsumeTracesByID_MultipleTraceIDs(t *testing.T) {
	ts, tb := getTelemetryAssets(t)

	// ConsumeTraces runs the export loop synchronously, so no locking is needed here.
	received := map[string]ptrace.Traces{}
	componentFactory := func(_ context.Context, endpoint string) (component.Component, error) {
		te := &mockTracesExporter{Component: mockComponent{}}
		te.ConsumeTracesFn = func(_ context.Context, td ptrace.Traces) error {
			got, ok := received[endpoint]
			if !ok {
				got = ptrace.NewTraces()
				received[endpoint] = got
			}
			td.ResourceSpans().MoveAndAppendTo(got.ResourceSpans())
			return nil
		}
		return te, nil
	}

	endpoints := []string{"endpoint-1", "endpoint-2", "endpoint-3"}
	cfg := &Config{
		Resolver: ResolverSettings{
			Static: configoptional.Some(StaticResolver{Hostnames: endpoints}),
		},
	}

	lb, err := newLoadBalancer(ts.Logger, cfg, componentFactory, tb)
	require.NoError(t, err)

	p, err := newTracesExporter(ts, cfg)
	require.NoError(t, err)
	require.Equal(t, traceIDRouting, p.routingKey)

	lb.addMissingExporters(t.Context(), endpoints)
	lb.res = &mockResolver{
		triggerCallbacks: true,
		onResolve: func(context.Context) ([]string, error) {
			return endpoints, nil
		},
	}
	p.loadBalancer = lb

	require.NoError(t, p.Start(t.Context(), componenttest.NewNopHost()))
	defer func() {
		require.NoError(t, p.Shutdown(t.Context()))
	}()

	// Spans for the same trace ID are intentionally non-contiguous so the grouping logic is
	// exercised. Each span records its origin resource/scope so preservation can be checked.
	td := ptrace.NewTraces()
	rsA := td.ResourceSpans().AppendEmpty()
	rsA.Resource().Attributes().PutStr("res", "res-A")
	ssA1 := rsA.ScopeSpans().AppendEmpty()
	ssA1.Scope().SetName("scope-A")
	ssA2 := rsA.ScopeSpans().AppendEmpty()
	ssA2.Scope().SetName("scope-B")
	rsB := td.ResourceSpans().AppendEmpty()
	rsB.Resource().Attributes().PutStr("res", "res-B")
	ssB1 := rsB.ScopeSpans().AppendEmpty()
	ssB1.Scope().SetName("scope-C")

	addSpan := func(ss ptrace.ScopeSpans, res string, tid pcommon.TraceID) {
		s := ss.Spans().AppendEmpty()
		s.SetTraceID(tid)
		s.Attributes().PutStr("origin-res", res)
		s.Attributes().PutStr("origin-scope", ss.Scope().Name())
	}
	addSpan(ssA1, "res-A", pcommon.TraceID{1})
	addSpan(ssA1, "res-A", pcommon.TraceID{2})
	addSpan(ssA1, "res-A", pcommon.TraceID{1})
	addSpan(ssA2, "res-A", pcommon.TraceID{3})
	addSpan(ssB1, "res-B", pcommon.TraceID{2})
	addSpan(ssB1, "res-B", pcommon.TraceID{4})
	addSpan(ssB1, "res-B", pcommon.TraceID{1})

	require.NoError(t, p.ConsumeTraces(t.Context(), td))

	totalSpans := 0
	spansPerTID := map[pcommon.TraceID]int{}
	for endpoint, got := range received {
		rss := got.ResourceSpans()
		for i := 0; i < rss.Len(); i++ {
			rs := rss.At(i)
			resAttr, ok := rs.Resource().Attributes().Get("res")
			require.True(t, ok)
			sss := rs.ScopeSpans()
			for j := 0; j < sss.Len(); j++ {
				ss := sss.At(j)
				spans := ss.Spans()
				for k := 0; k < spans.Len(); k++ {
					span := spans.At(k)
					totalSpans++

					// span landed on the backend selected for its trace ID
					tid := span.TraceID()
					assert.Equal(t, endpointWithPort(lb.ring.endpointFor(tid[:])), endpoint)

					// the span's source resource and scope traveled with it
					originRes, _ := span.Attributes().Get("origin-res")
					originScope, _ := span.Attributes().Get("origin-scope")
					assert.Equal(t, resAttr.Str(), originRes.Str())
					assert.Equal(t, ss.Scope().Name(), originScope.Str())

					spansPerTID[tid]++
				}
			}
		}
	}

	assert.Equal(t, 7, totalSpans)
	assert.Equal(t, map[pcommon.TraceID]int{
		{1}: 3,
		{2}: 2,
		{3}: 1,
		{4}: 1,
	}, spansPerTID)
}

func TestRandomnessIdentifier(t *testing.T) {
	p, err := newTracesExporter(exportertest.NewNopSettings(metadata.Type), randomnessConfig())
	require.NoError(t, err)
	require.Equal(t, randomnessRouting, p.routingKey)

	tid := pcommon.TraceID{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}
	fallback := sampling.TraceIDToRandomness(tid).RValue()

	for _, tt := range []struct {
		desc       string
		traceState string
		expected   string
	}{
		{"explicit rv", "ot=rv:aabbccddeeff00", "aabbccddeeff00"},
		{"rv with threshold", "ot=th:8;rv:aabbccddeeff00", "aabbccddeeff00"},
		{"no tracestate", "", fallback},
		{"vendor tracestate without rv", "vendor=value", fallback},
		{"ot without rv", "ot=th:8", fallback},
		{"unparseable rv", "ot=rv:zz", fallback},
		// A value-level parse error keeps the members that did parse, so a
		// valid rv survives a malformed sibling th.
		{"valid rv beside malformed th", "ot=rv:aabbccddeeff00;th:notathreshold", "aabbccddeeff00"},
		// An ot-section syntax error (th:0! is legal W3C but ! is not a legal
		// OTel value char) rejects the whole ot section, discarding the rv.
		{"valid rv beside ot-section syntax error", "ot=rv:aabbccddeeff00;th:0!", fallback},
		// Header-level W3C failures discard the whole tracestate up front,
		// including a valid rv, so these fall back to trace ID randomness.
		{"valid rv beside uppercase vendor key", "ot=rv:aabbccddeeff00,Vendor=up", fallback},
		{"valid rv in oversize header", "ot=rv:aabbccddeeff00,vendor=" + strings.Repeat("x", 1100), fallback},
		// The 32-member limit aborts the scan where it is hit, keeping the
		// members already parsed, so an rv before the cutoff survives.
		{"valid rv before member limit", "ot=rv:aabbccddeeff00," + strings.Repeat("v=x,", 34) + "vend=x", "aabbccddeeff00"},
	} {
		t.Run(tt.desc, func(t *testing.T) {
			span := ptrace.NewSpan()
			span.SetTraceID(tid)
			span.TraceState().FromRaw(tt.traceState)
			assert.Equal(t, tt.expected, string(p.randomnessIdentifier(t.Context(), span)))
		})
	}
}

// The unparseable metric counts traces that lost an rv to a parse error, not every parse
// error: a recovered rv routes the trace and is not counted, and neither is a failed header
// that never carried an rv, as the trace would have routed by trace ID regardless.
func TestRandomnessIdentifierUnparseableMetric(t *testing.T) {
	testTel := componenttest.NewTelemetry()
	defer func() { require.NoError(t, testTel.Shutdown(t.Context())) }()

	p, err := newTracesExporter(metadatatest.NewSettings(testTel), randomnessConfig())
	require.NoError(t, err)

	span := ptrace.NewSpan()
	span.SetTraceID(pcommon.TraceID{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16})

	// a recovered rv beside a malformed th routes the trace, no fallback
	span.TraceState().FromRaw("ot=rv:aabbccddeeff00;th:notathreshold")
	p.randomnessIdentifier(t.Context(), span)
	// a valid tracestate without an rv falls back, but had no parse error
	span.TraceState().FromRaw("vendor=value")
	p.randomnessIdentifier(t.Context(), span)
	// a header-level failure on a tracestate that never carried an rv is not counted
	span.TraceState().FromRaw("vendor=value,Bad=up")
	p.randomnessIdentifier(t.Context(), span)
	// an rv-shaped value in a vendor member is not an ot rv, not counted
	span.TraceState().FromRaw("vendor=rv:aabbccddeeff00,Bad=up")
	p.randomnessIdentifier(t.Context(), span)
	// an ot subkey that merely ends in "rv" (srv) is not an rv, not counted
	span.TraceState().FromRaw("ot=th:0;srv:x,Bad=up")
	p.randomnessIdentifier(t.Context(), span)
	// a header-level failure discards the rv and falls back, counted
	span.TraceState().FromRaw("ot=rv:aabbccddeeff00,Vendor=up")
	p.randomnessIdentifier(t.Context(), span)
	// an ot-section syntax error discards a real rv and falls back, counted
	span.TraceState().FromRaw("ot=rv:aabbccddeeff00;th:0!")
	p.randomnessIdentifier(t.Context(), span)

	metadatatest.AssertEqualLoadbalancerRandomnessTracestateUnparseable(t, testTel,
		[]metricdata.DataPoint[int64]{{Value: 2}},
		metricdatatest.IgnoreTimestamp())
}

func TestConsumeTracesByRandomness_SharedRVCoLocates(t *testing.T) {
	ts, tb := getTelemetryAssets(t)

	// ConsumeTraces runs the export loop synchronously, so no locking is needed here.
	received := map[string]ptrace.Traces{}
	componentFactory := func(_ context.Context, endpoint string) (component.Component, error) {
		te := &mockTracesExporter{Component: mockComponent{}}
		te.ConsumeTracesFn = func(_ context.Context, td ptrace.Traces) error {
			got, ok := received[endpoint]
			if !ok {
				got = ptrace.NewTraces()
				received[endpoint] = got
			}
			td.ResourceSpans().MoveAndAppendTo(got.ResourceSpans())
			return nil
		}
		return te, nil
	}

	endpoints := []string{"endpoint-1", "endpoint-2", "endpoint-3"}
	cfg := randomnessConfig()
	cfg.Resolver = ResolverSettings{
		Static: configoptional.Some(StaticResolver{Hostnames: endpoints}),
	}

	lb, err := newLoadBalancer(ts.Logger, cfg, componentFactory, tb)
	require.NoError(t, err)

	p, err := newTracesExporter(ts, cfg)
	require.NoError(t, err)
	require.Equal(t, randomnessRouting, p.routingKey)

	lb.addMissingExporters(t.Context(), endpoints)
	lb.res = &mockResolver{
		triggerCallbacks: true,
		onResolve: func(context.Context) ([]string, error) {
			return endpoints, nil
		},
	}
	p.loadBalancer = lb

	require.NoError(t, p.Start(t.Context(), componenttest.NewNopHost()))
	defer func() {
		require.NoError(t, p.Shutdown(t.Context()))
	}()

	// Distinct low-7-byte suffixes so each trace has its own trace ID randomness;
	// with shared randomness the assertions below could pass even if the rv were
	// ignored and every trace routed by trace ID.
	const sharedRV = "aabbccddeeff00"
	grouped1 := pcommon.TraceID{1, 0, 0, 0, 0, 0, 0, 0, 0, 0x11, 0x22, 0x33, 0x44, 0x55, 0x66, 0x77}
	grouped2 := pcommon.TraceID{2, 0, 0, 0, 0, 0, 0, 0, 0, 0x88, 0x99, 0xaa, 0xbb, 0xcc, 0xdd, 0xee}
	ungrouped := pcommon.TraceID{3, 0, 0, 0, 0, 0, 0, 0, 0, 0xde, 0xad, 0xbe, 0xef, 0x01, 0x02, 0x01}

	td := ptrace.NewTraces()
	ss := td.ResourceSpans().AppendEmpty().ScopeSpans().AppendEmpty()
	addSpan := func(tid pcommon.TraceID, traceState string) {
		s := ss.Spans().AppendEmpty()
		s.SetTraceID(tid)
		s.TraceState().FromRaw(traceState)
	}
	// two distinct traces sharing an rv, interleaved with a trace without one
	addSpan(grouped1, "ot=rv:"+sharedRV)
	addSpan(ungrouped, "")
	addSpan(grouped2, "ot=rv:"+sharedRV)
	addSpan(grouped1, "ot=rv:"+sharedRV)

	require.NoError(t, p.ConsumeTraces(t.Context(), td))

	groupedEndpoint := endpointWithPort(lb.ring.endpointFor([]byte(sharedRV)))
	ungroupedEndpoint := endpointWithPort(lb.ring.endpointFor([]byte(sampling.TraceIDToRandomness(ungrouped).RValue())))
	// The endpoints must differ for the assertions below to distinguish rv routing
	// from trace ID fallback; pick a different ungrouped suffix if this ever fails.
	require.NotEqual(t, groupedEndpoint, ungroupedEndpoint)

	spansPerEndpointTID := map[string]map[pcommon.TraceID]int{}
	for endpoint, got := range received {
		perTID := map[pcommon.TraceID]int{}
		spansPerEndpointTID[endpoint] = perTID
		for _, rs := range got.ResourceSpans().All() {
			for _, ss := range rs.ScopeSpans().All() {
				for _, span := range ss.Spans().All() {
					perTID[span.TraceID()]++
				}
			}
		}
	}

	// both traces sharing the rv landed on the backend for that rv
	assert.Equal(t, 2, spansPerEndpointTID[groupedEndpoint][grouped1])
	assert.Equal(t, 1, spansPerEndpointTID[groupedEndpoint][grouped2])
	// the trace without an rv landed on the backend for its trace ID randomness
	assert.Equal(t, 1, spansPerEndpointTID[ungroupedEndpoint][ungrouped])
}

// The sampling spec requires the rv to be constant across a trace's spans and the exporter
// relies on that contract rather than enforcing it: the backend is resolved from the first
// span seen for each trace ID in a batch. This pins that first-span-wins behavior for a
// trace that violates the contract.
func TestConsumeTracesByRandomness_FirstSpanWins(t *testing.T) {
	ts, tb := getTelemetryAssets(t)

	// ConsumeTraces runs the export loop synchronously, so no locking is needed here.
	received := map[string]ptrace.Traces{}
	componentFactory := func(_ context.Context, endpoint string) (component.Component, error) {
		te := &mockTracesExporter{Component: mockComponent{}}
		te.ConsumeTracesFn = func(_ context.Context, td ptrace.Traces) error {
			got, ok := received[endpoint]
			if !ok {
				got = ptrace.NewTraces()
				received[endpoint] = got
			}
			td.ResourceSpans().MoveAndAppendTo(got.ResourceSpans())
			return nil
		}
		return te, nil
	}

	endpoints := []string{"endpoint-1", "endpoint-2", "endpoint-3"}
	cfg := randomnessConfig()
	cfg.Resolver = ResolverSettings{
		Static: configoptional.Some(StaticResolver{Hostnames: endpoints}),
	}

	lb, err := newLoadBalancer(ts.Logger, cfg, componentFactory, tb)
	require.NoError(t, err)

	p, err := newTracesExporter(ts, cfg)
	require.NoError(t, err)

	lb.addMissingExporters(t.Context(), endpoints)
	lb.res = &mockResolver{
		triggerCallbacks: true,
		onResolve: func(context.Context) ([]string, error) {
			return endpoints, nil
		},
	}
	p.loadBalancer = lb

	require.NoError(t, p.Start(t.Context(), componenttest.NewNopHost()))
	defer func() {
		require.NoError(t, p.Shutdown(t.Context()))
	}()

	const firstRV = "aabbccddeeff00"
	const conflictingRV = "00112233445566"
	tid := pcommon.TraceID{1, 0, 0, 0, 0, 0, 0, 0, 0, 0x11, 0x22, 0x33, 0x44, 0x55, 0x66, 0x77}

	// one trace whose spans disagree on the rv, violating the spec contract
	td := ptrace.NewTraces()
	ss := td.ResourceSpans().AppendEmpty().ScopeSpans().AppendEmpty()
	for _, traceState := range []string{"ot=rv:" + firstRV, "ot=rv:" + conflictingRV, ""} {
		s := ss.Spans().AppendEmpty()
		s.SetTraceID(tid)
		s.TraceState().FromRaw(traceState)
	}

	require.NoError(t, p.ConsumeTraces(t.Context(), td))

	firstEndpoint := endpointWithPort(lb.ring.endpointFor([]byte(firstRV)))
	conflictingEndpoint := endpointWithPort(lb.ring.endpointFor([]byte(conflictingRV)))
	// The endpoints must differ for the assertion below to detect a span routed by the
	// conflicting rv; pick a different conflicting value if this ever fails.
	require.NotEqual(t, firstEndpoint, conflictingEndpoint)

	// all spans landed on the backend chosen for the first span's rv
	require.Len(t, received, 1)
	got, ok := received[firstEndpoint]
	require.True(t, ok)
	assert.Equal(t, 3, got.SpanCount())
}

// This test validates that exporter is can concurrently change the endpoints while consuming traces.
func TestConsumeTraces_ConcurrentResolverChange(t *testing.T) {
	ts, tb := getTelemetryAssets(t)
	consumeStarted := make(chan struct{})
	consumeDone := make(chan struct{})

	// imitate a slow exporter
	componentFactory := func(_ context.Context, _ string) (component.Component, error) {
		te := &mockTracesExporter{Component: mockComponent{}}
		te.ConsumeTracesFn = func(_ context.Context, _ ptrace.Traces) error {
			close(consumeStarted)
			time.Sleep(50 * time.Millisecond)
			return te.consumeErr
		}
		return te, nil
	}
	lb, err := newLoadBalancer(ts.Logger, simpleConfig(), componentFactory, tb)
	require.NotNil(t, lb)
	require.NoError(t, err)

	p, err := newTracesExporter(ts, simpleConfig())
	require.NotNil(t, p)
	require.NoError(t, err)
	assert.Equal(t, traceIDRouting, p.routingKey)

	endpoints := []string{"endpoint-1"}
	lb.res = &mockResolver{
		triggerCallbacks: true,
		onResolve: func(_ context.Context) ([]string, error) {
			return endpoints, nil
		},
	}
	p.loadBalancer = lb

	err = p.Start(t.Context(), componenttest.NewNopHost())
	require.NoError(t, err)
	defer func() {
		require.NoError(t, p.Shutdown(t.Context()))
	}()

	go func() {
		assert.NoError(t, p.ConsumeTraces(t.Context(), simpleTraces()))
		close(consumeDone)
	}()

	// update endpoint while consuming traces
	<-consumeStarted
	endpoints = []string{"endpoint-2"}
	endpoint, err := lb.res.resolve(t.Context())
	require.NoError(t, err)
	require.Equal(t, endpoints, endpoint)
	<-consumeDone
}

// TestConsumeTracesServiceBased verifies that service-based routing splits traces across
// backends deterministically: every span for a service lands on exactly the backend the
// consistent-hash ring selects for that service name.
func TestConsumeTracesServiceBased(t *testing.T) {
	ts, tb := getTelemetryAssets(t)

	// ConsumeTraces runs the export loop synchronously, so no locking is needed here.
	received := map[string]ptrace.Traces{}
	componentFactory := func(_ context.Context, endpoint string) (component.Component, error) {
		te := &mockTracesExporter{Component: mockComponent{}}
		te.ConsumeTracesFn = func(_ context.Context, td ptrace.Traces) error {
			got, ok := received[endpoint]
			if !ok {
				got = ptrace.NewTraces()
				received[endpoint] = got
			}
			td.ResourceSpans().MoveAndAppendTo(got.ResourceSpans())
			return nil
		}
		return te, nil
	}

	endpoints := []string{"endpoint-1", "endpoint-2", "endpoint-3"}
	cfg := &Config{
		Resolver: ResolverSettings{
			Static: configoptional.Some(StaticResolver{Hostnames: endpoints}),
		},
		RoutingKey: "service",
	}

	lb, err := newLoadBalancer(ts.Logger, cfg, componentFactory, tb)
	require.NoError(t, err)

	p, err := newTracesExporter(ts, cfg)
	require.NoError(t, err)
	require.Equal(t, svcRouting, p.routingKey)

	lb.addMissingExporters(t.Context(), endpoints)
	lb.res = &mockResolver{
		triggerCallbacks: true,
		onResolve: func(context.Context) ([]string, error) {
			return endpoints, nil
		},
	}
	p.loadBalancer = lb

	require.NoError(t, p.Start(t.Context(), componenttest.NewNopHost()))
	defer func() {
		require.NoError(t, p.Shutdown(t.Context()))
	}()

	// Build input: 3 services with 2 spans each, using distinct trace IDs to also
	// exercise the SplitTraces path that splits by (ResourceSpans, ScopeSpans, TraceID).
	services := []string{"svc-alpha", "svc-beta", "svc-gamma"}
	td := ptrace.NewTraces()
	for i, svc := range services {
		rs := td.ResourceSpans().AppendEmpty()
		rs.Resource().Attributes().PutStr("service.name", svc)
		ss := rs.ScopeSpans().AppendEmpty()
		ss.Spans().AppendEmpty().SetTraceID(pcommon.TraceID{byte(i*2 + 1)})
		ss.Spans().AppendEmpty().SetTraceID(pcommon.TraceID{byte(i*2 + 2)})
	}

	// Precompute expected backend for each service before calling ConsumeTraces.
	expectedEndpoint := make(map[string]string, len(services))
	distinctEndpoints := map[string]bool{}
	for _, svc := range services {
		routingKey := buildAttributeRoutingKeyStrValue("service.name", svc)
		ep := endpointWithPort(lb.ring.endpointFor([]byte(routingKey)))
		expectedEndpoint[svc] = ep
		distinctEndpoints[ep] = true
	}

	require.Greater(t, len(distinctEndpoints), 1,
		"service names must hash to at least two distinct endpoints; update service names if the ring layout changed")

	require.NoError(t, p.ConsumeTraces(t.Context(), td))

	totalSpans := 0
	for endpoint, got := range received {
		rss := got.ResourceSpans()
		for i := 0; i < rss.Len(); i++ {
			rs := rss.At(i)
			svcAttr, ok := rs.Resource().Attributes().Get("service.name")
			require.True(t, ok, "service.name attribute must be present on every ResourceSpans")
			svcName := svcAttr.Str()

			sss := rs.ScopeSpans()
			for j := 0; j < sss.Len(); j++ {
				spans := sss.At(j).Spans()
				for k := 0; k < spans.Len(); k++ {
					totalSpans++
					// Regression check: spans for a service must only appear on the
					// one backend that service hashes to.
					assert.Equal(t, expectedEndpoint[svcName], endpoint,
						"spans for service %q landed on %q but should be on %q",
						svcName, endpoint, expectedEndpoint[svcName])
				}
			}
		}
	}

	assert.Equal(t, 6, totalSpans)
}

func TestAttributeBasedRouting(t *testing.T) {
	for _, tc := range []struct {
		name       string
		attributes []string
		batch      ptrace.Traces
		res        map[string]bool
	}{
		{
			name: "service name",
			attributes: []string{
				"service.name",
			},
			batch: simpleTracesWithServiceName(),

			res: map[string]bool{
				"service.name=service-name-1|": true,
				"service.name=service-name-2|": true,
				"service.name=service-name-3|": true,
			},
		},
		{
			name: "span name",
			attributes: []string{
				"span.name",
			},
			batch: func() ptrace.Traces {
				traces := ptrace.NewTraces()
				traces.ResourceSpans().EnsureCapacity(1)

				span := traces.ResourceSpans().AppendEmpty().ScopeSpans().AppendEmpty().Spans().AppendEmpty()
				span.SetName("/foo/bar/baz")

				return traces
			}(),
			res: map[string]bool{
				"span.name=/foo/bar/baz|": true,
			},
		},
		{
			name: "span kind",
			attributes: []string{
				"span.kind",
			},
			batch: func() ptrace.Traces {
				traces := ptrace.NewTraces()
				traces.ResourceSpans().EnsureCapacity(1)

				span := traces.ResourceSpans().AppendEmpty().ScopeSpans().AppendEmpty().Spans().AppendEmpty()
				span.SetKind(ptrace.SpanKindClient)

				return traces
			}(),
			res: map[string]bool{
				"span.kind=Client|": true,
			},
		},
		{
			name: "composite; name & span kind",
			attributes: []string{
				"service.name",
				"span.kind",
			},
			batch: func() ptrace.Traces {
				traces := ptrace.NewTraces()
				traces.ResourceSpans().EnsureCapacity(1)

				res := traces.ResourceSpans().AppendEmpty()
				res.Resource().Attributes().PutStr("service.name", "service-name-1")

				span := res.ScopeSpans().AppendEmpty().Spans().AppendEmpty()
				span.SetKind(ptrace.SpanKindClient)

				return traces
			}(),
			res: map[string]bool{
				"service.name=service-name-1|span.kind=Client|": true,
			},
		},
		{
			name: "composite, but missing attr",
			attributes: []string{
				"missing.attribute",
				"span.kind",
			},
			batch: func() ptrace.Traces {
				traces := ptrace.NewTraces()
				traces.ResourceSpans().EnsureCapacity(1)

				span := traces.ResourceSpans().AppendEmpty().ScopeSpans().AppendEmpty().Spans().AppendEmpty()
				span.SetKind(ptrace.SpanKindServer)

				return traces
			}(),
			res: map[string]bool{
				"missing.attribute=|span.kind=Server|": true,
			},
		},
		{
			name: "span attribute",
			attributes: []string{
				"http.path",
			},
			batch: func() ptrace.Traces {
				traces := ptrace.NewTraces()
				traces.ResourceSpans().EnsureCapacity(1)

				span := traces.ResourceSpans().AppendEmpty().ScopeSpans().AppendEmpty().Spans().AppendEmpty()
				span.Attributes().PutStr("http.path", "/foo/bar/baz")

				return traces
			}(),
			res: map[string]bool{
				"http.path=/foo/bar/baz|": true,
			},
		},
		{
			name: "composite pseudo, resource and span attributes",
			attributes: []string{
				"service.name",
				"span.kind",
				"http.path",
			},
			batch: func() ptrace.Traces {
				traces := ptrace.NewTraces()
				traces.ResourceSpans().EnsureCapacity(1)

				res := traces.ResourceSpans().AppendEmpty()
				res.Resource().Attributes().PutStr("service.name", "service-name-1")

				span := res.ScopeSpans().AppendEmpty().Spans().AppendEmpty()
				span.SetKind(ptrace.SpanKindClient)
				span.Attributes().PutStr("http.path", "/foo/bar/baz")

				return traces
			}(),
			res: map[string]bool{
				"service.name=service-name-1|span.kind=Client|http.path=/foo/bar/baz|": true,
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, err := routingIdentifiersFromTraces(tc.batch, attrRouting, tc.attributes)
			assert.NoError(t, err)
			assert.Equal(t, res, tc.res)
		})
	}
}

func TestAttributeBasedRoutingStableEncodingAvoidsConcatenationCollisions(t *testing.T) {
	traces := ptrace.NewTraces()

	rs1 := traces.ResourceSpans().AppendEmpty()
	rs1.Resource().Attributes().PutStr("a", "foo")
	rs1.Resource().Attributes().PutStr("b", "bar")
	rs1.ScopeSpans().AppendEmpty().Spans().AppendEmpty()

	rs2 := traces.ResourceSpans().AppendEmpty()
	rs2.Resource().Attributes().PutStr("a", "foob")
	rs2.Resource().Attributes().PutStr("b", "ar")
	rs2.ScopeSpans().AppendEmpty().Spans().AppendEmpty()

	res, err := routingIdentifiersFromTraces(traces, attrRouting, []string{"a", "b"})
	require.NoError(t, err)
	assert.Equal(t, map[string]bool{
		"a=foo|b=bar|": true,
		"a=foob|b=ar|": true,
	}, res)
}

func TestAttributeBasedRoutingNonStringValues(t *testing.T) {
	traces := ptrace.NewTraces()

	rs1 := traces.ResourceSpans().AppendEmpty()
	rs1.Resource().Attributes().PutInt("shard", 1)
	rs1.ScopeSpans().AppendEmpty().Spans().AppendEmpty()

	rs2 := traces.ResourceSpans().AppendEmpty()
	rs2.Resource().Attributes().PutInt("shard", 2)
	rs2.ScopeSpans().AppendEmpty().Spans().AppendEmpty()

	res, err := routingIdentifiersFromTraces(traces, attrRouting, []string{"shard"})
	require.NoError(t, err)
	assert.Equal(t, map[string]bool{
		"shard=1|": true,
		"shard=2|": true,
	}, res)
}

func TestUnsupportedRoutingKeyInRouting(t *testing.T) {
	traces := ptrace.NewTraces()
	traces.ResourceSpans().EnsureCapacity(1)

	span := traces.ResourceSpans().AppendEmpty().ScopeSpans().AppendEmpty().Spans().AppendEmpty()
	span.SetKind(ptrace.SpanKindServer)

	_, err := routingIdentifiersFromTraces(traces, 38, []string{})
	assert.Equal(t, "unsupported routing_key: 38", err.Error())
}

func TestServiceBasedRoutingForSameTraceId(t *testing.T) {
	b := pcommon.TraceID([16]byte{1, 2, 3, 4})
	for _, tt := range []struct {
		desc       string
		batch      ptrace.Traces
		routingKey routingKey
		res        map[string]bool
	}{
		{
			"same trace id and different services - service based routing",
			twoServicesWithSameTraceID(),
			svcRouting,
			map[string]bool{"service.name=ad-service-1|": true, "service.name=get-recommendations-7|": true},
		},
		{
			"same trace id and different services - trace id routing",
			twoServicesWithSameTraceID(),
			traceIDRouting,

			map[string]bool{string(b[:]): true},
		},
	} {
		t.Run(tt.desc, func(t *testing.T) {
			res, err := routingIdentifiersFromTraces(tt.batch, tt.routingKey, []string{})
			assert.NoError(t, err)
			assert.Equal(t, res, tt.res)
		})
	}
}

func TestConsumeTracesExporterNoEndpoint(t *testing.T) {
	ts, tb := getTelemetryAssets(t)
	componentFactory := func(_ context.Context, _ string) (component.Component, error) {
		return newNopMockTracesExporter(), nil
	}
	lb, err := newLoadBalancer(ts.Logger, simpleConfig(), componentFactory, tb)
	require.NotNil(t, lb)
	require.NoError(t, err)

	p, err := newTracesExporter(ts, simpleConfig())
	require.NotNil(t, p)
	require.NoError(t, err)

	lb.res = &mockResolver{
		triggerCallbacks: true,
		onResolve: func(_ context.Context) ([]string, error) {
			return nil, nil
		},
	}
	p.loadBalancer = lb

	err = p.Start(t.Context(), componenttest.NewNopHost())
	require.NoError(t, err)
	defer func() {
		require.NoError(t, p.Shutdown(t.Context()))
	}()

	// test
	res := p.ConsumeTraces(t.Context(), simpleTraces())

	// verify
	assert.Error(t, res)
	assert.EqualError(t, res, fmt.Sprintf("couldn't find the exporter for the endpoint %q", ""))
}

func TestConsumeTracesUnexpectedExporterType(t *testing.T) {
	ts, tb := getTelemetryAssets(t)
	componentFactory := func(_ context.Context, _ string) (component.Component, error) {
		return newNopMockExporter(), nil
	}
	lb, err := newLoadBalancer(ts.Logger, simpleConfig(), componentFactory, tb)
	require.NotNil(t, lb)
	require.NoError(t, err)

	p, err := newTracesExporter(ts, simpleConfig())
	require.NotNil(t, p)
	require.NoError(t, err)

	// pre-load an exporter here, so that we don't use the actual OTLP exporter
	lb.addMissingExporters(t.Context(), []string{"endpoint-1"})
	lb.res = &mockResolver{
		triggerCallbacks: true,
		onResolve: func(_ context.Context) ([]string, error) {
			return []string{"endpoint-1"}, nil
		},
	}
	p.loadBalancer = lb

	err = p.Start(t.Context(), componenttest.NewNopHost())
	require.NoError(t, err)
	defer func() {
		require.NoError(t, p.Shutdown(t.Context()))
	}()

	// test
	res := p.ConsumeTraces(t.Context(), simpleTraces())

	// verify
	assert.Error(t, res)
	assert.EqualError(t, res, fmt.Sprintf("unable to export traces, unexpected exporter type: expected exporter.Traces but got %T", newNopMockExporter()))
}

func TestBatchWithTwoTraces(t *testing.T) {
	ts, tb := getTelemetryAssets(t)
	sink := new(consumertest.TracesSink)
	componentFactory := func(_ context.Context, _ string) (component.Component, error) {
		return newMockTracesExporter(sink.ConsumeTraces), nil
	}
	lb, err := newLoadBalancer(ts.Logger, simpleConfig(), componentFactory, tb)
	require.NotNil(t, lb)
	require.NoError(t, err)

	p, err := newTracesExporter(ts, simpleConfig())
	require.NotNil(t, p)
	require.NoError(t, err)

	p.loadBalancer = lb
	err = p.Start(t.Context(), componenttest.NewNopHost())
	require.NoError(t, err)

	lb.addMissingExporters(t.Context(), []string{"endpoint-1"})

	td := simpleTraces()
	appendSimpleTraceWithID(td.ResourceSpans().AppendEmpty(), [16]byte{2, 3, 4, 5})

	// test
	err = p.ConsumeTraces(t.Context(), td)

	// verify
	assert.NoError(t, err)
	assert.Len(t, sink.AllTraces(), 1)
	assert.Equal(t, 2, sink.AllTraces()[0].SpanCount())
}

func TestNoTracesInBatch(t *testing.T) {
	for _, tt := range []struct {
		desc         string
		batch        ptrace.Traces
		routingKey   routingKey
		routingAttrs []string
		err          error
	}{
		{
			"no resource spans",
			ptrace.NewTraces(),
			traceIDRouting,
			[]string{},
			errors.New("empty resource spans"),
		},
		{
			"no instrumentation library spans",
			func() ptrace.Traces {
				batch := ptrace.NewTraces()
				batch.ResourceSpans().AppendEmpty()
				return batch
			}(),
			traceIDRouting,
			[]string{},
			errors.New("empty scope spans"),
		},
		{
			"no spans",
			func() ptrace.Traces {
				batch := ptrace.NewTraces()
				batch.ResourceSpans().AppendEmpty().ScopeSpans().AppendEmpty()
				return batch
			}(),
			svcRouting,
			[]string{},
			errors.New("empty spans"),
		},
	} {
		t.Run(tt.desc, func(t *testing.T) {
			res, err := routingIdentifiersFromTraces(tt.batch, tt.routingKey, tt.routingAttrs)
			assert.Equal(t, err, tt.err)
			assert.Equal(t, res, map[string]bool(nil))
		})
	}
}

func TestRollingUpdatesWhenConsumeTraces(t *testing.T) {
	ts, tb := getTelemetryAssets(t)

	// this test is based on the discussion in the following issue for this exporter:
	// https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/1690
	// prepare

	// simulate rolling updates, the dns resolver should resolve in the following order
	// ["127.0.0.1"] -> ["127.0.0.1", "127.0.0.2"] -> ["127.0.0.2"]
	res, err := newDNSResolver(ts.Logger, "service-1", "", 5*time.Second, 1*time.Second, tb)
	require.NoError(t, err)

	mu := sync.Mutex{}
	var lastResolved []string
	res.onChange(func(s []string) {
		mu.Lock()
		lastResolved = s
		mu.Unlock()
	})

	resolverCh := make(chan struct{}, 1)
	counter := &atomic.Int64{}
	resolve := [][]net.IPAddr{
		{
			{IP: net.IPv4(127, 0, 0, 1)},
		}, {
			{IP: net.IPv4(127, 0, 0, 1)},
			{IP: net.IPv4(127, 0, 0, 2)},
		}, {
			{IP: net.IPv4(127, 0, 0, 2)},
		},
	}
	res.resolver = &mockDNSResolver{
		onLookupIPAddr: func(context.Context, string) ([]net.IPAddr, error) {
			if counter.Load() <= 2 {
				return resolve[counter.Load()], nil
			}

			if counter.Load() == 3 {
				// stop as soon as rolling updates end
				resolverCh <- struct{}{}
			}

			return resolve[2], nil
		},
	}
	res.resInterval = 100 * time.Millisecond

	cfg := &Config{
		Resolver: ResolverSettings{
			DNS: configoptional.Some(DNSResolver{Hostname: "service-1", Port: ""}),
		},
	}
	componentFactory := func(_ context.Context, _ string) (component.Component, error) {
		return newNopMockTracesExporter(), nil
	}
	lb, err := newLoadBalancer(ts.Logger, cfg, componentFactory, tb)
	require.NotNil(t, lb)
	require.NoError(t, err)

	p, err := newTracesExporter(ts, cfg)
	require.NotNil(t, p)
	require.NoError(t, err)

	lb.res = res
	p.loadBalancer = lb

	counter1 := &atomic.Int64{}
	counter2 := &atomic.Int64{}
	id1 := "127.0.0.1:4317"
	id2 := "127.0.0.2:4317"
	unreachableCh := make(chan struct{})
	defaultExporters := map[string]*wrappedExporter{
		id1: newWrappedExporter(newMockTracesExporter(func(_ context.Context, _ ptrace.Traces) error {
			counter1.Add(1)
			counter.Add(1)
			// simulate an unreachable backend
			<-unreachableCh
			return nil
		}), id1),
		id2: newWrappedExporter(newMockTracesExporter(func(_ context.Context, _ ptrace.Traces) error {
			counter2.Add(1)
			return nil
		}), id2),
	}

	// test
	err = p.Start(t.Context(), componenttest.NewNopHost())
	require.NoError(t, err)
	defer func() {
		require.NoError(t, p.Shutdown(t.Context()))
	}()
	// ensure using default exporters
	lb.updateLock.Lock()
	lb.exporters = defaultExporters
	lb.updateLock.Unlock()
	lb.res.onChange(func(_ []string) {
		lb.updateLock.Lock()
		lb.exporters = defaultExporters
		lb.updateLock.Unlock()
	})

	ctx, cancel := context.WithCancel(t.Context())
	var waitWG sync.WaitGroup
	// keep consuming traces every 2ms
	consumeCh := make(chan struct{})
	go func(ctx context.Context) {
		ticker := time.NewTicker(2 * time.Millisecond)
		for {
			select {
			case <-ctx.Done():
				consumeCh <- struct{}{}
				return
			case <-ticker.C:
				waitWG.Go(func() {
					assert.NoError(t, p.ConsumeTraces(ctx, randomTraces()))
				})
			}
		}
	}(ctx)

	// give limited but enough time to rolling updates. otherwise this test
	// will still pass due to the unreacheableCh that is used to simulate
	// unreachable backends.
	require.EventuallyWithT(t, func(tt *assert.CollectT) {
		require.Positive(tt, counter1.Load())
		require.Positive(tt, counter2.Load())
	}, 1*time.Second, 100*time.Millisecond)
	cancel()
	<-consumeCh

	// verify
	mu.Lock()
	require.Equal(t, []string{"127.0.0.2"}, lastResolved)
	mu.Unlock()

	close(unreachableCh)
	waitWG.Wait()
}

func benchConsumeTraces(b *testing.B, endpointsCount, tracesCount int) {
	ts, tb := getTelemetryAssets(b)
	sink := new(consumertest.TracesSink)
	componentFactory := func(_ context.Context, _ string) (component.Component, error) {
		return newMockTracesExporter(sink.ConsumeTraces), nil
	}

	endpoints := []string{}
	for i := range endpointsCount {
		endpoints = append(endpoints, fmt.Sprintf("endpoint-%d", i))
	}

	config := &Config{
		Resolver: ResolverSettings{
			Static: configoptional.Some(StaticResolver{Hostnames: endpoints}),
		},
	}

	lb, err := newLoadBalancer(ts.Logger, config, componentFactory, tb)
	require.NotNil(b, lb)
	require.NoError(b, err)

	p, err := newTracesExporter(exportertest.NewNopSettings(metadata.Type), config)
	require.NotNil(b, p)
	require.NoError(b, err)

	p.loadBalancer = lb

	err = p.Start(b.Context(), componenttest.NewNopHost())
	require.NoError(b, err)

	trace1 := ptrace.NewTraces()
	trace2 := ptrace.NewTraces()
	for i := range endpointsCount {
		for j := 0; j < tracesCount/endpointsCount; j++ {
			appendSimpleTraceWithID(trace2.ResourceSpans().AppendEmpty(), [16]byte{1, 2, 6, byte(i)})
		}
	}
	td := mergeTraces(trace1, trace2)

	b.ReportAllocs()
	for b.Loop() {
		err = p.ConsumeTraces(b.Context(), td)
		require.NoError(b, err)
	}

	b.StopTimer()
	err = p.Shutdown(b.Context())
	require.NoError(b, err)
}

func BenchmarkConsumeTraces_1E100T(b *testing.B) {
	benchConsumeTraces(b, 1, 100)
}

func BenchmarkConsumeTraces_1E1000T(b *testing.B) {
	benchConsumeTraces(b, 1, 1000)
}

func BenchmarkConsumeTraces_5E100T(b *testing.B) {
	benchConsumeTraces(b, 5, 100)
}

func BenchmarkConsumeTraces_5E500T(b *testing.B) {
	benchConsumeTraces(b, 5, 500)
}

func BenchmarkConsumeTraces_5E1000T(b *testing.B) {
	benchConsumeTraces(b, 5, 1000)
}

func BenchmarkConsumeTraces_10E100T(b *testing.B) {
	benchConsumeTraces(b, 10, 100)
}

func BenchmarkConsumeTraces_10E500T(b *testing.B) {
	benchConsumeTraces(b, 10, 500)
}

func BenchmarkConsumeTraces_10E1000T(b *testing.B) {
	benchConsumeTraces(b, 10, 1000)
}

func randomTraces() ptrace.Traces {
	v1 := uint8(rand.IntN(256))
	v2 := uint8(rand.IntN(256))
	v3 := uint8(rand.IntN(256))
	v4 := uint8(rand.IntN(256))
	traces := ptrace.NewTraces()
	appendSimpleTraceWithID(traces.ResourceSpans().AppendEmpty(), [16]byte{v1, v2, v3, v4})
	return traces
}

func simpleTraces() ptrace.Traces {
	traces := ptrace.NewTraces()
	appendSimpleTraceWithID(traces.ResourceSpans().AppendEmpty(), [16]byte{1, 2, 3, 4})
	return traces
}

func simpleTracesWithServiceName() ptrace.Traces {
	traces := ptrace.NewTraces()
	traces.ResourceSpans().EnsureCapacity(1)

	rspans := traces.ResourceSpans().AppendEmpty()
	rspans.Resource().Attributes().PutStr("service.name", "service-name-1")
	rspans.ScopeSpans().AppendEmpty().Spans().AppendEmpty().SetTraceID([16]byte{1, 2, 3, 4})

	bspans := traces.ResourceSpans().AppendEmpty()
	bspans.Resource().Attributes().PutStr("service.name", "service-name-2")
	bspans.ScopeSpans().AppendEmpty().Spans().AppendEmpty().SetTraceID([16]byte{1, 2, 3, 4})

	aspans := traces.ResourceSpans().AppendEmpty()
	aspans.Resource().Attributes().PutStr("service.name", "service-name-3")
	aspans.ScopeSpans().AppendEmpty().Spans().AppendEmpty().SetTraceID([16]byte{1, 2, 3, 5})

	return traces
}

func twoServicesWithSameTraceID() ptrace.Traces {
	traces := ptrace.NewTraces()
	traces.ResourceSpans().EnsureCapacity(2)
	rs1 := traces.ResourceSpans().AppendEmpty()
	rs1.Resource().Attributes().PutStr("service.name", "ad-service-1")
	appendSimpleTraceWithID(rs1, [16]byte{1, 2, 3, 4})
	rs2 := traces.ResourceSpans().AppendEmpty()
	rs2.Resource().Attributes().PutStr("service.name", "get-recommendations-7")
	appendSimpleTraceWithID(rs2, [16]byte{1, 2, 3, 4})
	return traces
}

func appendSimpleTraceWithID(dest ptrace.ResourceSpans, id pcommon.TraceID) {
	dest.ScopeSpans().AppendEmpty().Spans().AppendEmpty().SetTraceID(id)
}

func simpleConfig() *Config {
	return &Config{
		Resolver: ResolverSettings{
			Static: configoptional.Some(StaticResolver{Hostnames: []string{"endpoint-1"}}),
		},
	}
}

func serviceBasedRoutingConfig() *Config {
	return &Config{
		Resolver: ResolverSettings{
			Static: configoptional.Some(StaticResolver{Hostnames: []string{"endpoint-1", "endpoint-2"}}),
		},
		RoutingKey: "service",
	}
}

func randomnessConfig() *Config {
	return &Config{
		Resolver: ResolverSettings{
			Static: configoptional.Some(StaticResolver{Hostnames: []string{"endpoint-1", "endpoint-2"}}),
		},
		RoutingKey: "randomness",
	}
}

type mockTracesExporter struct {
	component.Component
	ConsumeTracesFn func(ctx context.Context, td ptrace.Traces) error
	consumeErr      error
}

func newMockTracesExporter(consumeTracesFn func(ctx context.Context, td ptrace.Traces) error) exporter.Traces {
	return &mockTracesExporter{
		Component:       mockComponent{},
		ConsumeTracesFn: consumeTracesFn,
	}
}

func newNopMockTracesExporter() exporter.Traces {
	return &mockTracesExporter{Component: mockComponent{}}
}

func (e *mockTracesExporter) Shutdown(context.Context) error {
	e.consumeErr = errors.New("exporter is shut down")
	return nil
}

func (*mockTracesExporter) Capabilities() consumer.Capabilities {
	return consumer.Capabilities{MutatesData: false}
}

func (e *mockTracesExporter) ConsumeTraces(ctx context.Context, td ptrace.Traces) error {
	if e.ConsumeTracesFn == nil {
		return e.consumeErr
	}
	return e.ConsumeTracesFn(ctx, td)
}

// traceIDForEndpoint brute-forces a trace ID that the ring routes to wantEndpoint.
func traceIDForEndpoint(t *testing.T, ring *hashRing, wantEndpoint string) pcommon.TraceID {
	t.Helper()
	for i := range uint64(1_000_000) {
		var tid [16]byte
		binary.BigEndian.PutUint64(tid[8:], i)
		if ring.endpointFor(tid[:]) == wantEndpoint {
			return pcommon.TraceID(tid)
		}
	}
	t.Fatalf("no trace id routed to %q", wantEndpoint)
	return pcommon.TraceID{}
}

// waitGroupReturns reports whether wg.Wait() completes within the timeout.
func waitGroupReturns(wg *sync.WaitGroup, timeout time.Duration) bool {
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-time.After(timeout):
		return false
	}
}

// Regression test for a consumeWG leak: when exporterAndEndpoint errors partway
// through a batch, backends already counted with consumeWG.Add(1) must still get
// Done(), otherwise wrappedExporter.Shutdown -> consumeWG.Wait() hangs forever.
func TestConsumeTracesByID_NoConsumeWGLeakOnResolveError(t *testing.T) {
	ts, tb := getTelemetryAssets(t)

	// The ring knows two endpoints, but only "good" has a resolved exporter, so a
	// trace ID routed to "missing" makes exporterAndEndpoint return an error.
	good := newWrappedExporter(newNopMockTracesExporter(), endpointWithPort("good"))
	lb := &loadBalancer{
		ring:      newHashRing([]string{"good", "missing"}),
		exporters: map[string]*wrappedExporter{endpointWithPort("good"): good},
	}
	e := &traceExporterImp{
		loadBalancer: lb,
		routingKey:   traceIDRouting,
		logger:       ts.Logger,
		telemetry:    tb,
	}

	tGood := traceIDForEndpoint(t, lb.ring, "good")
	tMissing := traceIDForEndpoint(t, lb.ring, "missing")

	td := ptrace.NewTraces()
	spans := td.ResourceSpans().AppendEmpty().ScopeSpans().AppendEmpty().Spans()
	spans.AppendEmpty().SetTraceID(tGood)    // routes to "good": consumeWG.Add(1)
	spans.AppendEmpty().SetTraceID(tMissing) // resolve error returns mid-batch

	require.Error(t, e.consumeTracesPerSpan(t.Context(), td, spanTraceIDIdentifier))
	require.True(t, waitGroupReturns(&good.consumeWG, time.Second),
		"consumeWG leaked on resolve error: Shutdown's Wait() would hang")
}

func TestConsumeTracesByIDRetriesOnlyFailedDestinations(t *testing.T) {
	ts, tb := getTelemetryAssets(t)
	goodEndpoint, failedEndpoint, rejectedEndpoint := "good", "failed", "rejected"
	ring := newHashRing([]string{goodEndpoint, failedEndpoint, rejectedEndpoint})
	goodID := traceIDForEndpoint(t, ring, goodEndpoint)
	failedID := traceIDForEndpoint(t, ring, failedEndpoint)
	rejectedID := traceIDForEndpoint(t, ring, rejectedEndpoint)

	var accepted []pcommon.TraceID
	good := newMockTracesExporter(func(_ context.Context, td ptrace.Traces) error {
		spans := td.ResourceSpans().At(0).ScopeSpans().At(0).Spans()
		for _, span := range spans.All() {
			accepted = append(accepted, span.TraceID())
		}
		return nil
	})
	temporaryErr := errors.New("gateway unavailable")
	failed := newMockTracesExporter(func(_ context.Context, td ptrace.Traces) error {
		require.Equal(t, 2, td.SpanCount())
		td.ResourceSpans().RemoveIf(func(ptrace.ResourceSpans) bool { return true })
		return temporaryErr
	})
	rejected := newMockTracesExporter(func(context.Context, ptrace.Traces) error {
		return consumererror.NewPermanent(errors.New("gateway rejected data"))
	})

	lb := &loadBalancer{
		ring: ring,
		exporters: map[string]*wrappedExporter{
			endpointWithPort(goodEndpoint):     newWrappedExporter(good, endpointWithPort(goodEndpoint)),
			endpointWithPort(failedEndpoint):   newWrappedExporter(failed, endpointWithPort(failedEndpoint)),
			endpointWithPort(rejectedEndpoint): newWrappedExporter(rejected, endpointWithPort(rejectedEndpoint)),
		},
	}
	e := &traceExporterImp{loadBalancer: lb, routingKey: traceIDRouting, logger: ts.Logger, telemetry: tb}

	input := ptrace.NewTraces()
	resource := input.ResourceSpans().AppendEmpty()
	resource.SetSchemaUrl("https://example.com/resource")
	resource.Resource().Attributes().PutStr("service.name", "test")
	scope := resource.ScopeSpans().AppendEmpty()
	scope.SetSchemaUrl("https://example.com/scope")
	scope.Scope().SetName("test")
	for _, id := range []pcommon.TraceID{goodID, failedID, rejectedID, failedID} {
		scope.Spans().AppendEmpty().SetTraceID(id)
	}

	err := e.ConsumeTraces(t.Context(), input)
	require.ErrorIs(t, err, temporaryErr)
	require.False(t, consumererror.IsPermanent(err))
	var failure consumererror.Traces
	require.ErrorAs(t, err, &failure)
	require.Equal(t, 4, input.SpanCount())
	require.Equal(t, 2, failure.Data().SpanCount())
	retryResource := failure.Data().ResourceSpans().At(0)
	assert.Equal(t, resource.SchemaUrl(), retryResource.SchemaUrl())
	assert.Equal(t, resource.Resource().Attributes().AsRaw(), retryResource.Resource().Attributes().AsRaw())
	retryScope := retryResource.ScopeSpans().At(0)
	assert.Equal(t, scope.SchemaUrl(), retryScope.SchemaUrl())
	assert.Equal(t, scope.Scope().Name(), retryScope.Scope().Name())
	require.Equal(t, []pcommon.TraceID{goodID}, accepted)

	lb.onBackendChanges([]string{goodEndpoint})
	t.Cleanup(lb.exportersShutdownWG.Wait)
	require.NoError(t, e.ConsumeTraces(t.Context(), failure.Data()))
	require.Equal(t, []pcommon.TraceID{goodID, failedID, failedID}, accepted)
}
