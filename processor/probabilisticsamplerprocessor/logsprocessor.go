// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package probabilisticsamplerprocessor // import "github.com/open-telemetry/opentelemetry-collector-contrib/processor/probabilisticsamplerprocessor"

import (
	"context"
	"errors"

	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/processor"
	"go.opentelemetry.io/collector/processor/processorhelper"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/sampling"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/probabilisticsamplerprocessor/internal/metadata"
)

type logsProcessor struct {
	sampler dataSampler

	samplingPriority string
	precision        int
	failClosed       bool
	logger           *zap.Logger
	telemetryBuilder *metadata.TelemetryBuilder
}

type recordCarrier struct {
	record plog.LogRecord

	parsedThreshold  sampling.Threshold
	parsedRandomness sampling.Randomness

	hasThreshold          bool
	hasRandomness         bool
	hasSamplingAttributes bool
	generatedRandomness   bool
}

var _ samplingCarrier = &recordCarrier{}

func newLogRecordCarrier(l plog.LogRecord) (*recordCarrier, error) {
	var ret error
	carrier := &recordCarrier{
		record: l,
	}
	attrs := l.Attributes()
	// Track presence independently of successful parsing: even empty or
	// non-string sampling attributes must prevent generated randomness.
	if value, ok := attrs.Get("sampling.threshold"); ok {
		carrier.hasSamplingAttributes = true
		if value.Type() == pcommon.ValueTypeStr && value.Str() != "" {
			th, err := sampling.TValueToThreshold(value.Str())
			if err != nil {
				ret = errors.Join(err, ret)
			} else {
				carrier.hasThreshold = true
				carrier.parsedThreshold = th
			}
		}
	}
	if value, ok := attrs.Get("sampling.randomness"); ok {
		carrier.hasSamplingAttributes = true
		if value.Type() == pcommon.ValueTypeStr && value.Str() != "" {
			rnd, err := sampling.RValueToRandomness(value.Str())
			if err != nil {
				ret = errors.Join(err, ret)
			} else {
				carrier.hasRandomness = true
				carrier.parsedRandomness = rnd
			}
		}
	}
	return carrier, ret
}

func (rc *recordCarrier) threshold() (sampling.Threshold, bool) {
	return rc.parsedThreshold, rc.hasThreshold
}

func (rc *recordCarrier) explicitRandomness() (randomnessNamer, bool) {
	if !rc.hasRandomness {
		return newMissingRandomnessMethod(), false
	}
	return newSamplingRandomnessMethod(rc.parsedRandomness), true
}

func (rc *recordCarrier) updateThreshold(th sampling.Threshold) error {
	exist, has := rc.threshold()
	if has && sampling.ThresholdLessThan(th, exist) {
		return sampling.ErrInconsistentSampling
	}
	rc.record.Attributes().PutStr("sampling.threshold", th.TValue())
	return nil
}

func (rc *recordCarrier) setExplicitRandomness(rnd randomnessNamer) {
	rc.parsedRandomness = rnd.randomness()
	rc.hasRandomness = true
	rc.generatedRandomness = false
	rc.record.Attributes().PutStr("sampling.randomness", rc.parsedRandomness.RValue())
}

func (rc *recordCarrier) clearThreshold() {
	rc.parsedThreshold = sampling.NeverSampleThreshold
	rc.hasThreshold = false
	rc.record.Attributes().Remove("sampling.threshold")
}

// setGeneratedRandomness keeps the generated value in the existing carrier.
// Only sampled records are reserialized, so dropped records are not mutated.
func (rc *recordCarrier) setGeneratedRandomness(rnd randomnessNamer) {
	rc.parsedRandomness = rnd.randomness()
	rc.generatedRandomness = true
}

func (rc *recordCarrier) reserialize() error {
	if rc.generatedRandomness {
		rc.setExplicitRandomness(newSamplingRandomnessMethod(rc.parsedRandomness))
	}
	return nil
}

func (*neverSampler) randomnessFromLogRecord(logRec plog.LogRecord) (randomnessNamer, samplingCarrier, error) {
	// We return a fake randomness value, since it will not be used.
	// This avoids a consistency check error for missing randomness.
	lrc, err := newLogRecordCarrier(logRec)
	return newSamplingPriorityMethod(sampling.AllProbabilitiesRandomness), lrc, err
}

// randomnessFromLogRecord (hashingSampler) uses a hash function over
// the TraceID or logs attribute source.
func (th *hashingSampler) randomnessFromLogRecord(logRec plog.LogRecord) (randomnessNamer, samplingCarrier, error) {
	rnd := newMissingRandomnessMethod()
	lrc, err := newLogRecordCarrier(logRec)

	if th.logsTraceIDEnabled {
		value := logRec.TraceID()
		if !value.IsEmpty() {
			rnd = newTraceIDHashingMethod(randomnessFromBytes(value[:], th.hashSeed))
		}
	}

	if isMissing(rnd) && th.logsRandomnessSourceAttribute != "" {
		if value, ok := logRec.Attributes().Get(th.logsRandomnessSourceAttribute); ok {
			by := getBytesFromValue(value)
			if len(by) > 0 {
				rnd = newAttributeHashingMethod(
					th.logsRandomnessSourceAttribute,
					randomnessFromBytes(by, th.hashSeed),
				)
			}
		}
	}

	if err != nil {
		// The sampling.randomness or sampling.threshold attributes
		// had a parse error, in this case.
		return rnd, nil, err
	} else if _, hasRnd := lrc.explicitRandomness(); hasRnd {
		// If the log record contains a randomness value, do not update.
		return rnd, nil, ErrRandomnessInUse
	} else if _, hasTh := lrc.threshold(); hasTh {
		// If the log record contains a threshold value, do not update.
		return rnd, nil, ErrThresholdInUse
	} else if !isMissing(rnd) {
		// When no sampling information is already present and we have
		// calculated new randomness, add it to the record.
		lrc.setExplicitRandomness(rnd)
	} else if logRec.TraceID().IsEmpty() && !lrc.hasSamplingAttributes {
		// No TraceID, no usable from_attribute and no sampling
		// attributes: generate randomness.  If the record is
		// sampled, it is written to sampling.randomness so that
		// downstream samplers reuse it.  With attribute_source:
		// record, a record that has a TraceID but lacks the
		// attribute still reports missing randomness.
		rnd = th.logsRandomSource.generate()
		lrc.setGeneratedRandomness(rnd)
	}

	return rnd, lrc, err
}

// randomnessFromLogRecord (hashingSampler) uses OTEP 235 semantic
// conventions basing its decision only on the TraceID.
func (ctc *consistentTracestateCommon) randomnessFromLogRecord(logRec plog.LogRecord) (randomnessNamer, samplingCarrier, error) {
	lrc, err := newLogRecordCarrier(logRec)
	rnd := newMissingRandomnessMethod()

	if err != nil {
		// Parse error in sampling.randomness or sampling.threshold
		return rnd, nil, err
	} else if rv, hasRnd := lrc.explicitRandomness(); hasRnd {
		rnd = rv
	} else if tid := logRec.TraceID(); !tid.IsEmpty() {
		rnd = newTraceIDW3CSpecMethod(sampling.TraceIDToRandomness(tid))
	} else if !lrc.hasSamplingAttributes {
		// No TraceID and no sampling attributes: generate
		// randomness.  A record that has a threshold but no
		// randomness still reports missing randomness.  If the
		// record is sampled, the randomness is written to
		// sampling.randomness so that downstream samplers reuse it.
		rnd = ctc.logsRandomSource.generate()
		lrc.setGeneratedRandomness(rnd)
	}

	return rnd, lrc, err
}

// logsProcessorOption modifies a logsProcessor after construction.
// It is used by tests to substitute a deterministic random source.
type logsProcessorOption func(*logsProcessor)

// newLogsProcessor returns a processor.LogsProcessor that will perform head sampling according to the given
// configuration.
func newLogsProcessor(ctx context.Context, set processor.Settings, nextConsumer consumer.Logs, cfg *Config, opts ...logsProcessorOption) (processor.Logs, error) {
	telemetryBuilder, err := metadata.NewTelemetryBuilder(set.TelemetrySettings)
	if err != nil {
		return nil, err
	}
	lsp := &logsProcessor{
		sampler:          makeSampler(cfg, true),
		samplingPriority: cfg.SamplingPriority,
		precision:        cfg.SamplingPrecision,
		failClosed:       cfg.FailClosed,
		logger:           set.Logger,
		telemetryBuilder: telemetryBuilder,
	}
	for _, opt := range opts {
		opt(lsp)
	}

	return processorhelper.NewLogs(
		ctx,
		set,
		cfg,
		nextConsumer,
		lsp.processLogs,
		processorhelper.WithCapabilities(consumer.Capabilities{MutatesData: true}),
	)
}

func (lsp *logsProcessor) processLogs(ctx context.Context, logsData plog.Logs) (plog.Logs, error) {
	logsData.ResourceLogs().RemoveIf(func(rl plog.ResourceLogs) bool {
		rl.ScopeLogs().RemoveIf(func(ill plog.ScopeLogs) bool {
			ill.LogRecords().RemoveIf(func(l plog.LogRecord) bool {
				return !commonShouldSampleLogic(
					ctx,
					l,
					lsp.sampler,
					lsp.failClosed,
					lsp.sampler.randomnessFromLogRecord,
					lsp.priorityFunc,
					"logs sampler",
					lsp.logger,
					lsp.telemetryBuilder.ProcessorProbabilisticSamplerCountLogsSampled,
				)
			})
			// Filter out empty ScopeLogs
			return ill.LogRecords().Len() == 0
		})
		// Filter out empty ResourceLogs
		return rl.ScopeLogs().Len() == 0
	})
	if logsData.ResourceLogs().Len() == 0 {
		return logsData, processorhelper.ErrSkipProcessingData
	}
	return logsData, nil
}

func (lsp *logsProcessor) priorityFunc(logRec plog.LogRecord, rnd randomnessNamer, threshold sampling.Threshold) (randomnessNamer, sampling.Threshold) {
	// Note: in logs, unlike traces, the sampling priority
	// attribute is interpreted as a request to be sampled.
	if lsp.samplingPriority != "" {
		priorityThreshold, has := lsp.logRecordToPriorityThreshold(logRec)
		if has {
			threshold = priorityThreshold
			rnd = newSamplingPriorityMethod(rnd.randomness()) // override policy name
		}
	}
	return rnd, threshold
}

func (lsp *logsProcessor) logRecordToPriorityThreshold(logRec plog.LogRecord) (sampling.Threshold, bool) {
	if localPriority, ok := logRec.Attributes().Get(lsp.samplingPriority); ok {
		// Potentially raise the sampling probability to minProb
		var minProb float64
		switch localPriority.Type() {
		case pcommon.ValueTypeDouble:
			minProb = localPriority.Double() / 100.0
		case pcommon.ValueTypeInt:
			minProb = float64(localPriority.Int()) / 100.0
		default:
			return sampling.NeverSampleThreshold, false
		}
		if minProb != 0 {
			if th, err := sampling.ProbabilityToThresholdWithPrecision(minProb, lsp.precision); err == nil {
				// The record has supplied a valid alternative sampling probability
				return th, true
			}
		}
	}
	return sampling.NeverSampleThreshold, false
}
