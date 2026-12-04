// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package probabilisticsamplerprocessor

import (
	"context"
	"fmt"
	"math"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/processor/processortest"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/sdk/metric/metricdata/metricdatatest"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/sampling"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/probabilisticsamplerprocessor/internal/metadata"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/probabilisticsamplerprocessor/internal/metadatatest"
)

const maxRandomness = sampling.MaxAdjustedCount - 1

// stridedCount is the length of the sequence returned by
// stridedSource.  The values k<<46 for k in [0, 1024) cover the
// 56-bit range evenly and include the boundaries of every
// threshold with 10 or fewer significant bits.
const stridedCount = 1024

// withRandomSource substitutes the source of generated randomness.
func withRandomSource(src randomSource) logsProcessorOption {
	return func(lsp *logsProcessor) {
		switch s := lsp.sampler.(type) {
		case *hashingSampler:
			s.logsRandomSource = src
		case *equalizingSampler:
			s.logsRandomSource = src
		case *proportionalSampler:
			s.logsRandomSource = src
		}
	}
}

// constantSource always returns v.
func constantSource(v uint64) randomSource {
	return func() uint64 { return v }
}

// alternatingSource returns 0, max, 0, max, ...  A value of 0 is
// sampled only at 100%; the maximum value is always sampled.
func alternatingSource() randomSource {
	n := 0
	return func() uint64 {
		n++
		if n%2 == 1 {
			return 0
		}
		return maxRandomness
	}
}

// stridedSource returns 0, 1<<46, 2<<46, ... (1023)<<46 and repeats.
func stridedSource() randomSource {
	k := uint64(0)
	return func() uint64 {
		v := (k % stridedCount) << 46
		k++
		return v
	}
}

// stridedExpected is the number of stridedSource values that a
// threshold samples, computed from the specification (T <= R).
func stridedExpected(th sampling.Threshold) int {
	n := 0
	for k := range uint64(stridedCount) {
		if k<<46 >= th.Unsigned() {
			n++
		}
	}
	return n
}

// binomialBounds returns an interval that contains the number of
// successes of Binomial(n, p) except with probability below 1e-8:
// six standard deviations on either side of the mean.
func binomialBounds(n int, p float64) (lo, hi int) {
	mean := float64(n) * p
	sd := math.Sqrt(float64(n) * p * (1 - p))
	return int(math.Floor(mean - 6*sd)), int(math.Ceil(mean + 6*sd))
}

// untraceableLogs returns n log records with no TraceID, no sampling
// attributes and no randomness attribute.  Every record has the same
// body, which shows that generated randomness does not depend on
// record contents.  Each record has a unique "id" attribute so that
// tests can follow individual records.
func untraceableLogs(n int) plog.Logs {
	logs := plog.NewLogs()
	lr := logs.ResourceLogs().AppendEmpty().ScopeLogs().AppendEmpty().LogRecords()
	for i := range n {
		rec := lr.AppendEmpty()
		rec.Body().SetStr("identical message")
		rec.Attributes().PutInt("id", int64(i))
	}
	return logs
}

func forEachRecord(ld plog.Logs, f func(plog.LogRecord)) {
	for i := 0; i < ld.ResourceLogs().Len(); i++ {
		sls := ld.ResourceLogs().At(i).ScopeLogs()
		for j := 0; j < sls.Len(); j++ {
			lrs := sls.At(j).LogRecords()
			for k := 0; k < lrs.Len(); k++ {
				f(lrs.At(k))
			}
		}
	}
}

type sampledRecord struct {
	rvalue string
	tvalue string
	rnd    sampling.Randomness
}

// collect returns the retained records by "id", checking that each
// has valid sampling.randomness and sampling.threshold attributes
// that are consistent with each other.
func collect(t *testing.T, sink *consumertest.LogsSink) map[int64]sampledRecord {
	t.Helper()
	out := map[int64]sampledRecord{}
	for _, ld := range sink.AllLogs() {
		forEachRecord(ld, func(rec plog.LogRecord) {
			id, ok := rec.Attributes().Get("id")
			require.True(t, ok)
			rv, ok := rec.Attributes().Get("sampling.randomness")
			require.True(t, ok, "retained record must carry sampling.randomness")
			require.Len(t, rv.Str(), 14, "R-value must have 14 hex digits")
			rnd, err := sampling.RValueToRandomness(rv.Str())
			require.NoError(t, err)
			tv, ok := rec.Attributes().Get("sampling.threshold")
			require.True(t, ok, "retained record must carry sampling.threshold")
			th, err := sampling.TValueToThreshold(tv.Str())
			require.NoError(t, err)
			require.True(t, th.ShouldSample(rnd), "threshold %s must be consistent with randomness %s", tv.Str(), rv.Str())
			_, dup := out[id.Int()]
			require.False(t, dup, "record %d retained twice", id.Int())
			out[id.Int()] = sampledRecord{rvalue: rv.Str(), tvalue: tv.Str(), rnd: rnd}
		})
	}
	return out
}

// configuredThreshold is the threshold that cfg applies to an item
// that arrives without a threshold.
func configuredThreshold(cfg *Config) sampling.Threshold {
	return makeSampler(cfg, true).decide(&recordCarrier{})
}

// TestLogsUntraceableRecordsAreSampled reproduces issue #52518: log
// records without a source of randomness are sampled at the
// configured rate in every mode with either fail_closed setting, and
// retained records carry the generated sampling.randomness and the
// configured sampling.threshold.  The generated values are a strided
// sequence, so the number of retained records is exact.
func TestLogsUntraceableRecordsAreSampled(t *testing.T) {
	type tcase struct {
		name string
		cfg  *Config
	}
	var cases []tcase
	for _, pct := range []float32{0, 10, 25, 50, 75, 100} {
		for _, mode := range AllModes {
			for _, failClosed := range []bool{true, false} {
				cases = append(cases, tcase{
					name: fmt.Sprint(mode, "_", pct, "_failclosed_", failClosed),
					cfg: &Config{
						SamplingPercentage: pct,
						Mode:               mode,
						FailClosed:         failClosed,
						AttributeSource:    traceIDAttributeSource,
						SamplingPrecision:  defaultPrecision,
					},
				})
			}
		}
		def := createDefaultConfig().(*Config)
		def.SamplingPercentage = pct
		cases = append(cases, tcase{name: fmt.Sprint("default_config_", pct), cfg: def})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			set := processortest.NewNopSettings(metadata.Type)
			logger, observed := observer.New(zap.DebugLevel)
			set.Logger = zap.New(logger)
			sink := new(consumertest.LogsSink)
			lp, err := newLogsProcessor(t.Context(), set, sink, tc.cfg, withRandomSource(stridedSource()))
			require.NoError(t, err)
			require.NoError(t, lp.ConsumeLogs(t.Context(), untraceableLogs(stridedCount)))
			require.Empty(t, observed.All(), "generated randomness is not an error")

			got := collect(t, sink)
			if tc.cfg.SamplingPercentage == 0 {
				require.Empty(t, got)
				return
			}
			want := configuredThreshold(tc.cfg)
			require.Len(t, got, stridedExpected(want))
			// The configured percentage, not the threshold
			// computed by the processor, bounds the count.
			assert.InDelta(t, float64(tc.cfg.SamplingPercentage)/100*stridedCount, float64(len(got)), 2)
			for _, r := range got {
				require.Equal(t, want.TValue(), r.tvalue)
			}
		})
	}
}

// TestLogsUntraceableDefaultSource checks the sampling rate with the
// default random source in each mode.
func TestLogsUntraceableDefaultSource(t *testing.T) {
	const n = 4000
	for _, mode := range AllModes {
		t.Run(string(mode), func(t *testing.T) {
			cfg := &Config{SamplingPercentage: 25, Mode: mode, FailClosed: true, SamplingPrecision: defaultPrecision}
			sink := new(consumertest.LogsSink)
			lp, err := newLogsProcessor(t.Context(), processortest.NewNopSettings(metadata.Type), sink, cfg)
			require.NoError(t, err)
			require.NoError(t, lp.ConsumeLogs(t.Context(), untraceableLogs(n)))
			got := collect(t, sink)
			lo, hi := binomialBounds(n, configuredThreshold(cfg).Probability())
			require.GreaterOrEqual(t, len(got), lo)
			require.LessOrEqual(t, len(got), hi)
		})
	}
}

// TestGeneratedRandomnessCarrier verifies that generation uses the ordinary
// carrier and defers writing the attribute until the record is retained.
func TestGeneratedRandomnessCarrier(t *testing.T) {
	for _, mode := range AllModes {
		t.Run(string(mode), func(t *testing.T) {
			cfg := &Config{
				SamplingPercentage: 50,
				Mode:               mode,
				AttributeSource:    traceIDAttributeSource,
				SamplingPrecision:  defaultPrecision,
			}
			sampler := makeSampler(cfg, true)
			withRandomSource(constantSource(maxRandomness))(&logsProcessor{sampler: sampler})
			record := plog.NewLogRecord()
			rnd, carrier, err := sampler.randomnessFromLogRecord(record)
			require.NoError(t, err)
			require.IsType(t, &recordCarrier{}, carrier)
			require.Equal(t, "generated_randomness", rnd.policyName())
			_, present := record.Attributes().Get("sampling.randomness")
			require.False(t, present)
			_, explicit := carrier.explicitRandomness()
			require.False(t, explicit)
			require.NoError(t, carrier.updateThreshold(sampler.decide(carrier)))
			require.NoError(t, carrier.reserialize())
			value, present := record.Attributes().Get("sampling.randomness")
			require.True(t, present)
			require.Equal(t, rnd.randomness().RValue(), value.Str())
		})
	}
}

// TestLogsRandomnessSources checks which records receive generated
// randomness and that existing sources and sampling metadata are
// handled as before.  Cases marked "inherited" document upstream
// behavior that this change does not alter.
func TestLogsRandomnessSources(t *testing.T) {
	const generated = uint64(0x00abcdef012345) // has leading zeros
	const generatedRValue = "00abcdef012345"
	// W3C randomness of this TraceID is 0x80000000000000.
	tid := mustParseTID("fefefefefefefefefe80000000000000")
	tidHash := randomnessFromBytes(tid[:], defaultHashSeed).RValue()

	consistent := []SamplerMode{Equalizing, Proportional}
	hash := []SamplerMode{HashSeed}
	type tcase struct {
		name       string
		modes      []SamplerMode
		pct        float32 // default 100
		source     AttributeSource
		fromAttr   string
		failClosed bool
		tid        pcommon.TraceID
		attrs      map[string]any

		sampled bool
		// expected record attributes when sampled
		expect map[string]any
		// substring of the first logged error; empty means
		// nothing is logged.
		log string
	}
	missingRnd := map[string]any{"sampling.randomness": generatedRValue, "sampling.threshold": "0"}
	cases := []tcase{
		// Generated randomness.
		{name: "no trace ID and no metadata", modes: AllModes, failClosed: true, sampled: true, expect: missingRnd},
		{name: "missing configured attribute", modes: hash, source: recordAttributeSource, fromAttr: "logID", failClosed: true, sampled: true, expect: missingRnd},
		{name: "missing configured attribute traceID source", modes: hash, fromAttr: "logID", failClosed: true, sampled: true, expect: missingRnd},
		{
			name: "empty string attribute", modes: hash, source: recordAttributeSource, fromAttr: "logID", failClosed: true,
			attrs: map[string]any{"logID": ""}, sampled: true,
			expect: map[string]any{"logID": "", "sampling.randomness": generatedRValue, "sampling.threshold": "0"},
		},
		{
			name: "empty bytes attribute", modes: hash, source: recordAttributeSource, fromAttr: "logID", failClosed: true,
			attrs: map[string]any{"logID": []byte{}}, sampled: true,
			expect: map[string]any{"logID": []byte(nil), "sampling.randomness": generatedRValue, "sampling.threshold": "0"},
		},
		{
			// from_attribute is not a source in these modes.
			name: "configured attribute ignored by consistent modes", modes: consistent, source: recordAttributeSource, fromAttr: "logID",
			failClosed: true, attrs: map[string]any{"logID": "abc"}, sampled: true,
			expect: map[string]any{"logID": "abc", "sampling.randomness": generatedRValue, "sampling.threshold": "0"},
		},

		// Existing sources keep precedence.
		{
			name: "valid configured attribute", modes: hash, source: recordAttributeSource, fromAttr: "logID", failClosed: true,
			attrs: map[string]any{"logID": "abc"}, sampled: true,
			expect: map[string]any{"logID": "abc", "sampling.randomness": randomnessFromBytes([]byte("abc"), defaultHashSeed).RValue(), "sampling.threshold": "0"},
		},
		{
			name: "valid trace ID hash_seed", modes: hash, failClosed: true, tid: tid, sampled: true,
			expect: map[string]any{"sampling.randomness": tidHash, "sampling.threshold": "0"},
		},
		{name: "valid trace ID", modes: consistent, failClosed: true, tid: tid, sampled: true, expect: map[string]any{"sampling.threshold": "0"}},
		{
			// Outside the approved condition (empty TraceID).
			name: "record source with trace ID and missing attribute", modes: hash, source: recordAttributeSource, fromAttr: "logID",
			failClosed: true, tid: tid, log: "missing randomness",
		},
		{
			name: "existing explicit randomness", modes: consistent, failClosed: true,
			attrs: map[string]any{"sampling.randomness": "f2341234123412"}, sampled: true,
			expect: map[string]any{"sampling.randomness": "f2341234123412", "sampling.threshold": "0"},
		},
		{
			// Explicit randomness wins over the TraceID: at 50%
			// the TraceID would be sampled, the explicit value
			// is not.
			name: "explicit randomness over trace ID", modes: consistent, pct: 50, failClosed: true, tid: tid,
			attrs: map[string]any{"sampling.randomness": "7fffffffffffff"},
		},
		{
			name: "explicit randomness hash_seed fail closed", modes: hash, failClosed: true,
			attrs: map[string]any{"sampling.randomness": "f2341234123412"}, log: "item has sampling randomness",
		},
		{
			name: "explicit randomness hash_seed fail open", modes: hash,
			attrs: map[string]any{"sampling.randomness": "f2341234123412"}, sampled: true,
			expect: map[string]any{"sampling.randomness": "f2341234123412"}, log: "item has sampling randomness",
		},
		{
			name: "explicit randomness and trace ID hash_seed", modes: hash, failClosed: true, tid: tid,
			attrs: map[string]any{"sampling.randomness": "f2341234123412"}, log: "item has sampling randomness",
		},

		// Malformed metadata is reported, never replaced by
		// generated randomness.
		{name: "malformed randomness", modes: AllModes, failClosed: true, attrs: map[string]any{"sampling.randomness": "not-hex"}, log: "r-value must have 14 hex digits"},
		{
			name: "malformed randomness fail open", modes: AllModes, attrs: map[string]any{"sampling.randomness": "not-hex"}, sampled: true,
			expect: map[string]any{"sampling.randomness": "not-hex"}, log: "r-value must have 14 hex digits",
		},
		{name: "malformed randomness with trace ID", modes: AllModes, failClosed: true, tid: tid, attrs: map[string]any{"sampling.randomness": "not-hex"}, log: "r-value must have 14 hex digits"},
		{
			name: "malformed randomness with configured attribute fail open", modes: hash, source: recordAttributeSource, fromAttr: "logID",
			attrs: map[string]any{"logID": "abc", "sampling.randomness": "not-hex"}, sampled: true,
			expect: map[string]any{"logID": "abc", "sampling.randomness": "not-hex"}, log: "r-value must have 14 hex digits",
		},
		{name: "malformed threshold", modes: AllModes, failClosed: true, attrs: map[string]any{"sampling.threshold": "zzz"}, log: "invalid syntax"},
		{
			name: "malformed threshold fail open", modes: AllModes, attrs: map[string]any{"sampling.threshold": "zzz"}, sampled: true,
			expect: map[string]any{"sampling.threshold": "zzz"}, log: "invalid syntax",
		},
		{name: "malformed threshold with trace ID", modes: AllModes, failClosed: true, tid: tid, attrs: map[string]any{"sampling.threshold": "zzz"}, log: "invalid syntax"},
		{name: "empty randomness", modes: AllModes, failClosed: true, attrs: map[string]any{"sampling.randomness": ""}, log: "missing randomness"},
		{name: "non-string randomness", modes: AllModes, failClosed: true, attrs: map[string]any{"sampling.randomness": int64(5)}, log: "missing randomness"},
		{
			// Inherited: failing open applies the 100% threshold.
			name: "non-string randomness fail open", modes: AllModes, attrs: map[string]any{"sampling.randomness": int64(5)}, sampled: true,
			expect: map[string]any{"sampling.randomness": int64(5), "sampling.threshold": "0"}, log: "missing randomness",
		},
		{name: "empty threshold", modes: AllModes, failClosed: true, attrs: map[string]any{"sampling.threshold": ""}, log: "missing randomness"},
		{name: "non-string threshold", modes: AllModes, failClosed: true, attrs: map[string]any{"sampling.threshold": int64(8)}, log: "missing randomness"},
		{
			// Inherited: failing open replaces the unusable
			// threshold with the 100% threshold.
			name: "non-string threshold fail open", modes: AllModes, attrs: map[string]any{"sampling.threshold": int64(8)}, sampled: true,
			expect: map[string]any{"sampling.threshold": "0"}, log: "missing randomness",
		},
		{
			// Inherited: hash_seed replaces an unusable
			// randomness attribute with its hashed value.
			name: "non-string randomness with trace ID hash_seed", modes: hash, failClosed: true, tid: tid,
			attrs: map[string]any{"sampling.randomness": int64(5)}, sampled: true,
			expect: map[string]any{"sampling.randomness": tidHash, "sampling.threshold": "0"},
		},
		{
			name: "inconsistent randomness and threshold", modes: consistent, failClosed: true,
			attrs: map[string]any{"sampling.randomness": "00000000000000", "sampling.threshold": "8"}, log: "inconsistent arriving threshold",
		},
		{name: "threshold only", modes: consistent, failClosed: true, attrs: map[string]any{"sampling.threshold": "8"}, log: "missing randomness"},
		{
			// The threshold cannot be lowered, so it is left
			// unchanged, and no randomness is added.
			name: "threshold only fail open", modes: consistent, attrs: map[string]any{"sampling.threshold": "8"}, sampled: true,
			expect: map[string]any{"sampling.threshold": "8"}, log: "missing randomness",
		},
		{name: "threshold only hash_seed", modes: hash, failClosed: true, attrs: map[string]any{"sampling.threshold": "8"}, log: "item has sampling threshold"},
		{
			name: "threshold and trace ID", modes: consistent, failClosed: true, tid: tid, attrs: map[string]any{"sampling.threshold": "8"},
			sampled: true, expect: map[string]any{"sampling.threshold": "8"},
		},
	}
	for _, tc := range cases {
		for _, mode := range tc.modes {
			t.Run(fmt.Sprint(tc.name, "_", mode), func(t *testing.T) {
				source := tc.source
				if source == "" {
					source = traceIDAttributeSource
				}
				pct := tc.pct
				if pct == 0 {
					pct = 100
				}
				cfg := &Config{
					SamplingPercentage: pct,
					Mode:               mode,
					HashSeed:           defaultHashSeed,
					FailClosed:         tc.failClosed,
					AttributeSource:    source,
					FromAttribute:      tc.fromAttr,
					SamplingPrecision:  defaultPrecision,
				}
				set := processortest.NewNopSettings(metadata.Type)
				logger, observed := observer.New(zap.DebugLevel)
				set.Logger = zap.New(logger)
				sink := new(consumertest.LogsSink)
				lp, err := newLogsProcessor(t.Context(), set, sink, cfg, withRandomSource(constantSource(generated)))
				require.NoError(t, err)

				logs := plog.NewLogs()
				rec := logs.ResourceLogs().AppendEmpty().ScopeLogs().AppendEmpty().LogRecords().AppendEmpty()
				rec.SetTraceID(tc.tid)
				require.NoError(t, rec.Attributes().FromRaw(tc.attrs))

				require.NoError(t, lp.ConsumeLogs(t.Context(), logs))

				if tc.log == "" {
					require.Empty(t, observed.All())
				} else {
					require.NotEmpty(t, observed.All())
					require.ErrorContains(t, observed.All()[0].Context[0].Interface.(error), tc.log)
				}
				if !tc.sampled {
					require.Equal(t, 0, sink.LogRecordCount())
					return
				}
				require.Equal(t, 1, sink.LogRecordCount())
				got := sink.AllLogs()[0].ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0)
				assert.Equal(t, tc.expect, got.Attributes().AsRaw())
			})
		}
	}
}

// TestLogsGeneratedRandomnessBoundaries checks the R-value encoding of
// generated randomness at the edges of the 56-bit range.
func TestLogsGeneratedRandomnessBoundaries(t *testing.T) {
	for _, tc := range []struct {
		value  uint64
		rvalue string
	}{
		{0, "00000000000000"},
		{1, "00000000000001"},
		{0x0000ab00000000, "0000ab00000000"},
		{1 << 55, "80000000000000"},
		{maxRandomness, "ffffffffffffff"},
		// A source must return 56 bits; extra bits are discarded.
		{1<<56 | 5, "00000000000005"},
		{math.MaxUint64, "ffffffffffffff"},
	} {
		t.Run(tc.rvalue, func(t *testing.T) {
			rnd := constantSource(tc.value).generate()
			require.Equal(t, "generated_randomness", rnd.policyName())
			require.Equal(t, tc.rvalue, rnd.randomness().RValue())

			for _, mode := range AllModes {
				sink := new(consumertest.LogsSink)
				cfg := &Config{SamplingPercentage: 100, Mode: mode, FailClosed: true, SamplingPrecision: defaultPrecision}
				lp, err := newLogsProcessor(t.Context(), processortest.NewNopSettings(metadata.Type), sink, cfg, withRandomSource(constantSource(tc.value)))
				require.NoError(t, err)
				require.NoError(t, lp.ConsumeLogs(t.Context(), untraceableLogs(1)))
				got := collect(t, sink)
				require.Len(t, got, 1)
				require.Equal(t, tc.rvalue, got[0].rvalue)
			}
		})
	}
}

// TestDefaultRandomSource checks that the default source produces
// 56-bit values with uniform high and low bits.  Repeated values are
// valid and are not checked.
func TestDefaultRandomSource(t *testing.T) {
	const n = 64000
	var high [16]int
	low := 0
	for range n {
		v := randomSource(nil).generate().randomness().Unsigned()
		require.LessOrEqual(t, v, maxRandomness)
		high[v>>52]++
		low += int(v & 1)
	}
	lo, hi := binomialBounds(n, 1.0/16)
	for i, c := range high {
		require.GreaterOrEqual(t, c, lo, "bucket %x", i)
		require.LessOrEqual(t, c, hi, "bucket %x", i)
	}
	lo, hi = binomialBounds(n, 0.5)
	require.GreaterOrEqual(t, low, lo)
	require.LessOrEqual(t, low, hi)
}

// TestLogsMultiHopSampling constructs two sampling stages in series.
// The randomness generated by the first stage must be reused by the
// second stage, so that the second stage keeps exactly the records
// whose propagated randomness passes its threshold.
func TestLogsMultiHopSampling(t *testing.T) {
	cfg := func(mode SamplerMode, pct float32) *Config {
		return &Config{
			SamplingPercentage: pct,
			Mode:               mode,
			FailClosed:         true,
			AttributeSource:    traceIDAttributeSource,
			SamplingPrecision:  defaultPrecision,
		}
	}
	th := func(p float64) string {
		t, err := sampling.ProbabilityToThresholdWithPrecision(p, defaultPrecision)
		if err != nil {
			panic(err)
		}
		return t.TValue()
	}
	for _, tc := range []struct {
		name         string
		first, again *Config
		firstTValue  string
		finalTValue  string
	}{
		{"equalizing_50_equalizing_50", cfg(Equalizing, 50), cfg(Equalizing, 50), "8", "8"},
		{"equalizing_50_equalizing_25", cfg(Equalizing, 50), cfg(Equalizing, 25), "8", "c"},
		{"equalizing_25_equalizing_50", cfg(Equalizing, 25), cfg(Equalizing, 50), "c", "c"},
		{"proportional_50_proportional_50", cfg(Proportional, 50), cfg(Proportional, 50), "8", "c"},
		{"proportional_50_proportional_20", cfg(Proportional, 50), cfg(Proportional, 20), "8", th(0.1)},
		{"hash_seed_50_equalizing_50", cfg(HashSeed, 50), cfg(Equalizing, 50), "8", "8"},
		{"hash_seed_50_proportional_50", cfg(HashSeed, 50), cfg(Proportional, 50), "8", "c"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first := new(consumertest.LogsSink)
			lp1, err := newLogsProcessor(t.Context(), processortest.NewNopSettings(metadata.Type), first, tc.first, withRandomSource(stridedSource()))
			require.NoError(t, err)
			require.NoError(t, lp1.ConsumeLogs(t.Context(), untraceableLogs(stridedCount)))
			hop1 := collect(t, first)
			firstTh, err := sampling.TValueToThreshold(tc.firstTValue)
			require.NoError(t, err)
			require.Len(t, hop1, stridedExpected(firstTh))
			for _, r := range hop1 {
				require.Equal(t, tc.firstTValue, r.tvalue)
			}

			// Forward a copy of the first stage's output to
			// the second stage, which must not generate
			// randomness.
			final := new(consumertest.LogsSink)
			set := processortest.NewNopSettings(metadata.Type)
			logger, observed := observer.New(zap.DebugLevel)
			set.Logger = zap.New(logger)
			lp2, err := newLogsProcessor(t.Context(), set, final, tc.again, withRandomSource(func() uint64 {
				panic("second stage generated randomness")
			}))
			require.NoError(t, err)
			for _, ld := range first.AllLogs() {
				cp := plog.NewLogs()
				ld.CopyTo(cp)
				require.NoError(t, lp2.ConsumeLogs(t.Context(), cp))
			}
			require.Empty(t, observed.All())
			hop2 := collect(t, final)

			finalTh, err := sampling.TValueToThreshold(tc.finalTValue)
			require.NoError(t, err)
			require.Len(t, hop2, stridedExpected(finalTh))
			// Exactly the first-stage records whose randomness
			// passes the final threshold are kept, with
			// unchanged randomness.
			for id, r1 := range hop1 {
				r2, kept := hop2[id]
				require.Equal(t, finalTh.ShouldSample(r1.rnd), kept, "record %d", id)
				if kept {
					require.Equal(t, r1.rvalue, r2.rvalue, "randomness changed for record %d", id)
					require.Equal(t, tc.finalTValue, r2.tvalue)
				}
			}
		})
	}
}

// TestLogsGeneratedRandomnessPriority checks that sampling priority
// sets the threshold for records with generated randomness when the
// sampling percentage is not zero.  The policy reported in telemetry
// is sampling_priority.
func TestLogsGeneratedRandomnessPriority(t *testing.T) {
	for _, mode := range AllModes {
		for _, prio := range []float64{50, 100} {
			t.Run(fmt.Sprint(mode, "_", prio), func(t *testing.T) {
				cfg := &Config{
					SamplingPercentage: 10,
					SamplingPriority:   "prio",
					Mode:               mode,
					FailClosed:         true,
					SamplingPrecision:  defaultPrecision,
				}
				logs := untraceableLogs(stridedCount)
				forEachRecord(logs, func(rec plog.LogRecord) {
					rec.Attributes().PutDouble("prio", prio)
				})
				tt := componenttest.NewTelemetry()
				t.Cleanup(func() {
					require.NoError(t, tt.Shutdown(context.Background())) //nolint:usetesting // cleanup after ctx cancel
				})
				sink := new(consumertest.LogsSink)
				lp, err := newLogsProcessor(t.Context(), metadatatest.NewSettings(tt), sink, cfg, withRandomSource(stridedSource()))
				require.NoError(t, err)
				require.NoError(t, lp.ConsumeLogs(t.Context(), logs))
				got := collect(t, sink)

				want, err := sampling.ProbabilityToThresholdWithPrecision(prio/100, defaultPrecision)
				require.NoError(t, err)
				require.Len(t, got, stridedExpected(want))
				for _, r := range got {
					require.Equal(t, want.TValue(), r.tvalue)
				}

				dps := []metricdata.DataPoint[int64]{{
					Value:      int64(len(got)),
					Attributes: attribute.NewSet(attribute.String("policy", "sampling_priority"), attribute.String("sampled", "true")),
				}}
				if len(got) < stridedCount {
					dps = append(dps, metricdata.DataPoint[int64]{
						Value:      int64(stridedCount - len(got)),
						Attributes: attribute.NewSet(attribute.String("policy", "sampling_priority"), attribute.String("sampled", "false")),
					})
				}
				metadatatest.AssertEqualProcessorProbabilisticSamplerCountLogsSampled(t, tt, dps,
					metricdatatest.IgnoreTimestamp(), metricdatatest.IgnoreExemplars())
			})
		}
	}
}

// TestLogsZeroPercentPriority documents inherited behavior that this
// change does not alter.  With sampling_percentage: 0 no randomness is
// generated; a record that sampling priority retains carries the
// priority threshold but no sampling.randomness, whether or not it has
// a TraceID, and even when its TraceID randomness is below that
// threshold.
func TestLogsZeroPercentPriority(t *testing.T) {
	lowTID := mustParseTID("fefefefefefefefefe00000000000000") // W3C randomness 0
	for _, mode := range AllModes {
		for _, tc := range []struct {
			name string
			tid  pcommon.TraceID
		}{
			{"untraceable", pcommon.TraceID{}},
			{"trace_id_below_threshold", lowTID},
		} {
			t.Run(fmt.Sprint(mode, "_", tc.name), func(t *testing.T) {
				cfg := &Config{
					SamplingPercentage: 0,
					SamplingPriority:   "prio",
					Mode:               mode,
					FailClosed:         true,
					SamplingPrecision:  defaultPrecision,
				}
				sink := new(consumertest.LogsSink)
				lp, err := newLogsProcessor(t.Context(), processortest.NewNopSettings(metadata.Type), sink, cfg, withRandomSource(func() uint64 {
					panic("randomness generated at 0%")
				}))
				require.NoError(t, err)
				logs := plog.NewLogs()
				rec := logs.ResourceLogs().AppendEmpty().ScopeLogs().AppendEmpty().LogRecords().AppendEmpty()
				rec.SetTraceID(tc.tid)
				rec.Attributes().PutDouble("prio", 50)
				require.NoError(t, lp.ConsumeLogs(t.Context(), logs))
				require.Equal(t, 1, sink.LogRecordCount())
				got := sink.AllLogs()[0].ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0)
				assert.Equal(t, map[string]any{"prio": 50.0, "sampling.threshold": "8"}, got.Attributes().AsRaw())
			})
		}
	}
}

// TestLogsGeneratedRandomnessConcurrent runs the default source from
// many goroutines; run with -race.
func TestLogsGeneratedRandomnessConcurrent(t *testing.T) {
	const workers, per = 8, 1000
	for _, mode := range AllModes {
		t.Run(string(mode), func(t *testing.T) {
			cfg := &Config{SamplingPercentage: 50, Mode: mode, FailClosed: true, SamplingPrecision: defaultPrecision}
			sink := new(consumertest.LogsSink)
			lp, err := newLogsProcessor(t.Context(), processortest.NewNopSettings(metadata.Type), sink, cfg)
			require.NoError(t, err)
			var wg sync.WaitGroup
			errs := make([]error, workers)
			for w := range workers {
				wg.Go(func() {
					errs[w] = lp.ConsumeLogs(t.Context(), untraceableLogs(per))
				})
			}
			wg.Wait()
			for _, err := range errs {
				require.NoError(t, err)
			}
			lo, hi := binomialBounds(workers*per, 0.5)
			require.GreaterOrEqual(t, sink.LogRecordCount(), lo)
			require.LessOrEqual(t, sink.LogRecordCount(), hi)
		})
	}
}

// TestLogsGeneratedRandomnessBatches checks empty input and data with
// several resource and scope groups.
func TestLogsGeneratedRandomnessBatches(t *testing.T) {
	for _, mode := range AllModes {
		t.Run(string(mode), func(t *testing.T) {
			cfg := &Config{SamplingPercentage: 50, Mode: mode, FailClosed: true, SamplingPrecision: defaultPrecision}
			sink := new(consumertest.LogsSink)
			lp, err := newLogsProcessor(t.Context(), processortest.NewNopSettings(metadata.Type), sink, cfg, withRandomSource(alternatingSource()))
			require.NoError(t, err)

			require.NoError(t, lp.ConsumeLogs(t.Context(), plog.NewLogs()))
			require.Equal(t, 0, sink.LogRecordCount())

			// 3 resources x 2 scopes x 4 records, plus one
			// empty scope and one scope whose only record
			// is dropped.
			logs := plog.NewLogs()
			id := int64(0)
			for range 3 {
				rl := logs.ResourceLogs().AppendEmpty()
				for range 2 {
					lr := rl.ScopeLogs().AppendEmpty().LogRecords()
					for range 4 {
						lr.AppendEmpty().Attributes().PutInt("id", id)
						id++
					}
				}
			}
			logs.ResourceLogs().At(0).ScopeLogs().AppendEmpty()
			logs.ResourceLogs().AppendEmpty().ScopeLogs().AppendEmpty().LogRecords().AppendEmpty().Attributes().PutInt("id", id)

			require.NoError(t, lp.ConsumeLogs(t.Context(), logs))
			got := collect(t, sink)
			// alternatingSource retains the odd-numbered records.
			require.Len(t, got, 12)
			for id := range got {
				require.Equal(t, int64(1), id%2, "record %d", id)
			}
			out := sink.AllLogs()[0]
			require.Equal(t, 3, out.ResourceLogs().Len())
			for i := range 3 {
				require.Equal(t, 2, out.ResourceLogs().At(i).ScopeLogs().Len())
			}
		})
	}
}

func TestLogsGeneratedRandomnessTelemetry(t *testing.T) {
	tt := componenttest.NewTelemetry()
	t.Cleanup(func() {
		require.NoError(t, tt.Shutdown(context.Background())) //nolint:usetesting // cleanup after ctx cancel
	})
	cfg := &Config{SamplingPercentage: 50, Mode: Equalizing, FailClosed: true, SamplingPrecision: defaultPrecision}
	sink := new(consumertest.LogsSink)
	lp, err := newLogsProcessor(t.Context(), metadatatest.NewSettings(tt), sink, cfg, withRandomSource(alternatingSource()))
	require.NoError(t, err)
	require.NoError(t, lp.ConsumeLogs(t.Context(), untraceableLogs(4)))
	require.Equal(t, 2, sink.LogRecordCount())

	metadatatest.AssertEqualProcessorProbabilisticSamplerCountLogsSampled(t, tt,
		[]metricdata.DataPoint[int64]{
			{
				Value: 2,
				Attributes: attribute.NewSet(
					attribute.String("policy", "generated_randomness"),
					attribute.String("sampled", "true"),
				),
			},
			{
				Value: 2,
				Attributes: attribute.NewSet(
					attribute.String("policy", "generated_randomness"),
					attribute.String("sampled", "false"),
				),
			},
		},
		metricdatatest.IgnoreTimestamp(),
		metricdatatest.IgnoreExemplars(),
	)
}
