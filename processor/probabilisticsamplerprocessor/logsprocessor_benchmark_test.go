// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package probabilisticsamplerprocessor

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/processor/processortest"

	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/probabilisticsamplerprocessor/internal/metadata"
)

// benchmarkLogs measures processing of batches of 1000 records.  The
// processor removes records from its input, so each iteration needs a
// fresh copy.  A fixed pool of copies is refilled while the timer is
// stopped, which bounds memory use and keeps copying out of the
// measurement.
func benchmarkLogs(b *testing.B, cfg *Config, mk func(i int, rec plog.LogRecord)) {
	b.Helper()
	const (
		batch = 1000
		pool  = 16
	)
	lp, err := newLogsProcessor(b.Context(), processortest.NewNopSettings(metadata.Type), consumertest.NewNop(), cfg)
	require.NoError(b, err)

	src := plog.NewLogs()
	lr := src.ResourceLogs().AppendEmpty().ScopeLogs().AppendEmpty().LogRecords()
	for i := range batch {
		mk(i, lr.AppendEmpty())
	}
	inputs := make([]plog.Logs, pool)
	for i := range inputs {
		inputs[i] = plog.NewLogs()
		src.CopyTo(inputs[i])
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if i > 0 && i%pool == 0 {
			b.StopTimer()
			for _, in := range inputs {
				src.CopyTo(in)
			}
			b.StartTimer()
		}
		_ = lp.ConsumeLogs(b.Context(), inputs[i%pool])
	}
}

func benchTraceID(i int, rec plog.LogRecord) {
	var tid pcommon.TraceID
	for j := range tid {
		tid[j] = byte(i*31 + j*7 + 1)
	}
	rec.SetTraceID(tid)
	rec.Body().SetStr("message")
}

func benchUntraceable(_ int, rec plog.LogRecord) {
	rec.Body().SetStr("message")
}

func BenchmarkLogsRandomness(b *testing.B) {
	for _, mode := range AllModes {
		for _, pct := range []float32{10, 50} {
			cfg := &Config{
				SamplingPercentage: pct,
				Mode:               mode,
				FailClosed:         true,
				AttributeSource:    traceIDAttributeSource,
				SamplingPrecision:  defaultPrecision,
			}
			b.Run(fmt.Sprint(mode, "/pct=", pct, "/trace_id"), func(b *testing.B) { benchmarkLogs(b, cfg, benchTraceID) })
			b.Run(fmt.Sprint(mode, "/pct=", pct, "/untraceable"), func(b *testing.B) { benchmarkLogs(b, cfg, benchUntraceable) })
		}
	}
}
