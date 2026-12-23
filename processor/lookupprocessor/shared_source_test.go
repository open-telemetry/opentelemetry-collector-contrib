// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package lookupprocessor

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/collector/processor"
	"go.opentelemetry.io/collector/processor/processortest"

	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/lookupprocessor/internal/metadata"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/lookupprocessor/lookupsource"
)

// countingSource counts how often sources are created, started, shut down
// and looked up.
type countingSource struct {
	creates, starts, shutdowns, lookups atomic.Int32
}

func (c *countingSource) factory() lookupsource.SourceFactory {
	return lookupsource.NewSourceFactory(
		"counting",
		func() lookupsource.SourceConfig { return &mockSourceConfig{} },
		func(context.Context, lookupsource.CreateSettings, lookupsource.SourceConfig) (lookupsource.Source, error) {
			c.creates.Add(1)
			return lookupsource.NewSource(
				func(context.Context, string) (any, bool, error) {
					c.lookups.Add(1)
					return "value", true, nil
				},
				func() string { return "counting" },
				func(context.Context, component.Host) error {
					c.starts.Add(1)
					return nil
				},
				func(context.Context) error {
					c.shutdowns.Add(1)
					return nil
				},
			), nil
		},
	)
}

func sharedTestConfig(factory processor.Factory) *Config {
	cfg := factory.CreateDefaultConfig().(*Config)
	cfg.Source.Type = "counting"
	cfg.Lookups = []LookupConfig{{
		Key:        `resource.attributes["key"]`,
		Attributes: []AttributeMapping{{Destination: "result"}},
	}}
	return cfg
}

func createAllSignals(t *testing.T, factory processor.Factory, set processor.Settings, cfg component.Config) []component.Component {
	logs, err := factory.CreateLogs(t.Context(), set, cfg, consumertest.NewNop())
	require.NoError(t, err)
	traces, err := factory.CreateTraces(t.Context(), set, cfg, consumertest.NewNop())
	require.NoError(t, err)
	metrics, err := factory.CreateMetrics(t.Context(), set, cfg, consumertest.NewNop())
	require.NoError(t, err)
	return []component.Component{logs, traces, metrics}
}

func TestSourceSharedAcrossSignals(t *testing.T) {
	counts := &countingSource{}
	factory := NewFactoryWithOptions(WithSources(counts.factory()))
	cfg := sharedTestConfig(factory)
	set := processortest.NewNopSettings(metadata.Type)

	procs := createAllSignals(t, factory, set, cfg)
	assert.Equal(t, int32(1), counts.creates.Load())

	for _, p := range procs {
		require.NoError(t, p.Start(t.Context(), componenttest.NewNopHost()))
	}
	assert.Equal(t, int32(1), counts.starts.Load())

	logs := plog.NewLogs()
	rl := logs.ResourceLogs().AppendEmpty()
	rl.Resource().Attributes().PutStr("key", "k")
	rl.ScopeLogs().AppendEmpty().LogRecords().AppendEmpty()
	require.NoError(t, procs[0].(processor.Logs).ConsumeLogs(t.Context(), logs))
	traces := ptrace.NewTraces()
	rs := traces.ResourceSpans().AppendEmpty()
	rs.Resource().Attributes().PutStr("key", "k")
	rs.ScopeSpans().AppendEmpty().Spans().AppendEmpty()
	require.NoError(t, procs[1].(processor.Traces).ConsumeTraces(t.Context(), traces))
	metrics := pmetric.NewMetrics()
	rm := metrics.ResourceMetrics().AppendEmpty()
	rm.Resource().Attributes().PutStr("key", "k")
	rm.ScopeMetrics().AppendEmpty().Metrics().AppendEmpty().SetEmptyGauge().DataPoints().AppendEmpty()
	require.NoError(t, procs[2].(processor.Metrics).ConsumeMetrics(t.Context(), metrics))
	assert.Equal(t, int32(3), counts.lookups.Load())

	require.NoError(t, procs[0].Shutdown(t.Context()))
	require.NoError(t, procs[1].Shutdown(t.Context()))
	assert.Zero(t, counts.shutdowns.Load(), "source shut down while a processor still uses it")
	require.NoError(t, procs[2].Shutdown(t.Context()))
	assert.Equal(t, int32(1), counts.shutdowns.Load())

	// Once every user has shut down, the same component builds a new source.
	logsProc, err := factory.CreateLogs(t.Context(), set, cfg, consumertest.NewNop())
	require.NoError(t, err)
	assert.Equal(t, int32(2), counts.creates.Load())
	require.NoError(t, logsProc.Shutdown(t.Context()))
}

func TestSourceNotSharedBetweenComponents(t *testing.T) {
	counts := &countingSource{}
	factory := NewFactoryWithOptions(WithSources(counts.factory()))

	setA := processortest.NewNopSettings(metadata.Type)
	setA.ID = component.MustNewIDWithName(metadata.Type.String(), "a")
	setB := processortest.NewNopSettings(metadata.Type)
	setB.ID = component.MustNewIDWithName(metadata.Type.String(), "b")

	procs := append(
		createAllSignals(t, factory, setA, sharedTestConfig(factory)),
		createAllSignals(t, factory, setB, sharedTestConfig(factory))...,
	)
	assert.Equal(t, int32(2), counts.creates.Load())

	for _, p := range procs {
		require.NoError(t, p.Start(t.Context(), componenttest.NewNopHost()))
	}
	assert.Equal(t, int32(2), counts.starts.Load())
	for _, p := range procs {
		require.NoError(t, p.Shutdown(t.Context()))
	}
	assert.Equal(t, int32(2), counts.shutdowns.Load())
}

func TestSharedSourceConcurrentStartShutdown(t *testing.T) {
	counts := &countingSource{}
	factory := NewFactoryWithOptions(WithSources(counts.factory()))
	procs := createAllSignals(t, factory, processortest.NewNopSettings(metadata.Type), sharedTestConfig(factory))

	var wg sync.WaitGroup
	for _, p := range procs {
		wg.Go(func() { assert.NoError(t, p.Start(t.Context(), componenttest.NewNopHost())) })
	}
	wg.Wait()
	for _, p := range procs {
		wg.Go(func() { assert.NoError(t, p.Shutdown(t.Context())) })
	}
	wg.Wait()

	assert.Equal(t, int32(1), counts.creates.Load())
	assert.Equal(t, int32(1), counts.starts.Load())
	assert.Equal(t, int32(1), counts.shutdowns.Load())
}

func TestSharedSourceFailedSignalDoesNotHoldSource(t *testing.T) {
	counts := &countingSource{}
	factory := NewFactoryWithOptions(WithSources(counts.factory()))
	cfg := sharedTestConfig(factory)
	cfg.Lookups[0].Key = `log.attributes["key"]`
	set := processortest.NewNopSettings(metadata.Type)

	logs, err := factory.CreateLogs(t.Context(), set, cfg, consumertest.NewNop())
	require.NoError(t, err)
	// The log path is invalid for spans, so the traces processor fails to build.
	_, err = factory.CreateTraces(t.Context(), set, cfg, consumertest.NewNop())
	require.Error(t, err)

	require.NoError(t, logs.Start(t.Context(), componenttest.NewNopHost()))
	require.NoError(t, logs.Shutdown(t.Context()))
	assert.Equal(t, int32(1), counts.shutdowns.Load())
}
