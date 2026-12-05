// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package tailsamplingprocessor

import (
	"context"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/collector/processor/processortest"

	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/tailsamplingprocessor/internal/metadata"
)

func newSingleSpanTraces(id byte) ptrace.Traces {
	td := ptrace.NewTraces()
	span := td.ResourceSpans().AppendEmpty().ScopeSpans().AppendEmpty().Spans().AppendEmpty()
	span.SetTraceID(pcommon.TraceID{id})
	span.SetSpanID(pcommon.SpanID{id})
	return td
}

// TestConsumeTracesHonorsCallerContext checks that a caller whose context ends
// while the shard is saturated gets the context's error, that nothing is
// queued for later forwarding, and that its data is left intact for a retry.
func TestConsumeTracesHonorsCallerContext(t *testing.T) {
	cfg := Config{
		SamplingStrategy:        samplingStrategyTraceComplete,
		DecisionWait:            defaultTestDecisionWait,
		NumTraces:               100,
		ExpectedNewTracesPerSec: 100,
		NumShards:               1,
		PolicyCfgs:              testPolicy,
	}
	// The processor is deliberately not started, so nothing drains the shard's
	// queue and it stays saturated once full.
	sp, err := newShardedTracesProcessor(t.Context(), processortest.NewNopSettings(metadata.Type), consumertest.NewNop(), cfg)
	require.NoError(t, err)
	shard := sp.shards[0]

	for i := range runtime.NumCPU() {
		require.NoError(t, sp.ConsumeTraces(t.Context(), newSingleSpanTraces(byte(i+1))))
	}
	queued := len(shard.workChan)

	td := newSingleSpanTraces(0xff)
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()

	errCh := make(chan error, 1)
	go func() { errCh <- sp.ConsumeTraces(ctx, td) }()

	select {
	case err := <-errCh:
		require.ErrorIs(t, err, context.DeadlineExceeded)
	case <-time.After(5 * time.Second):
		t.Fatal("ConsumeTraces kept blocking after the caller's context ended")
	}

	assert.Len(t, shard.workChan, queued, "an abandoned call must not leave a batch queued")
	assert.Equal(t, 1, td.SpanCount(), "data must be untouched so the caller can retry")
}
