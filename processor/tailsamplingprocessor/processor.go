// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package tailsamplingprocessor // import "github.com/open-telemetry/opentelemetry-collector-contrib/processor/tailsamplingprocessor"

import (
	"container/list"
	"context"
	"errors"
	"fmt"
	"math"
	"runtime"
	"slices"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/collector/processor"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"

	pkgsampling "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/sampling"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/tailsamplingprocessor/cache"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/tailsamplingprocessor/internal/idbatcher"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/tailsamplingprocessor/internal/metadata"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/tailsamplingprocessor/internal/sampling"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/tailsamplingprocessor/internal/tailstorageextension"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/tailsamplingprocessor/internal/telemetry"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/tailsamplingprocessor/pkg/samplingpolicy"
)

// policy combines a sampling policy evaluator with the destinations to be
// used for that policy.
type policy struct {
	// name used to identify this policy instance.
	name string
	// evaluator that decides if a trace is sampled or not by this policy instance.
	evaluator samplingpolicy.ThresholdEvaluator
	// attribute to use in the telemetry to denote the policy.
	attribute metric.MeasurementOption
	// isDrop indicates this is a drop policy.
	isDrop bool
}

// TraceData is a wrapper around the publically used samplingpolicy.TraceData
// that tracks information related to the decision making process but not
// needed by any sampler implementations.
type TraceData struct {
	samplingpolicy.TraceData
	FinalDecision  samplingpolicy.Decision
	FinalThreshold pkgsampling.Threshold
	PolicyName     string

	arrivalTime   time.Time
	decisionTime  time.Time
	deleteElement *list.Element
	batchID       uint64
}

// DecisionHook is called when a sampling decision is made for a trace. When
// the processor is configured with num_shards greater than 1, hooks are
// invoked concurrently from multiple shard goroutines and must be safe for
// concurrent use.
type DecisionHook func(ctx context.Context, id pcommon.TraceID, td *TraceData)

type tailSamplingSpanProcessor struct {
	ctx context.Context

	set       processor.Settings
	telemetry *metadata.TelemetryBuilder
	logger    *zap.Logger
	tracer    trace.Tracer

	deleteTraceQueue   *list.List
	nextConsumer       consumer.Traces
	policies           []*policy
	idToTrace          map[pcommon.TraceID]*TraceData
	tailStorage        tailstorageextension.TailStorage
	tickerFrequency    time.Duration
	decisionBatcher    idbatcher.Batcher
	sampledIDCache     cache.Cache
	nonSampledIDCache  cache.Cache
	recordPolicy       bool
	useTracestate      bool
	sampleOnFirstMatch bool
	blockOnOverflow    bool
	maxTraceSizeBytes  uint64

	cfg  Config
	host component.Host

	// tracesOnMemory is shared across all shards of the same processor; see
	// shardShared for the rationale.
	tracesOnMemory *atomic.Int64

	sampledHooks    []DecisionHook
	nonSampledHooks []DecisionHook

	newPolicyChan    chan newPolicyCmd
	newTraceSizeChan chan uint64
	workChan         chan []traceBatch
	// slots bounds the number of batches that ConsumeTraces may have queued
	// for this shard. A slot is reserved before the caller's data is split
	// (see reserveSlot) and released when the loop dequeues the batch, so a
	// caller whose context ends while the shard is saturated can be turned
	// away with its data still intact.
	slots    chan struct{}
	doneChan chan struct{}

	// tickChan triggers ticks and responds on the provided channel when the tick is complete.
	// this is used in tests to produce deterministic ticks.
	tickChan chan chan struct{}
}

func newTracesProcessor(ctx context.Context, set processor.Settings, nextConsumer consumer.Traces, cfg Config) (processor.Traces, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}

	return newShardedTracesProcessor(ctx, set, nextConsumer, cfg)
}

// newShardProcessor creates a single shard: an independent event loop with
// its own trace storage and decision batcher. Shards are created and routed
// to by the shardedProcessor returned from newTracesProcessor.
func newShardProcessor(ctx context.Context, set processor.Settings, nextConsumer consumer.Traces, cfg Config, shared shardShared) (*tailSamplingSpanProcessor, error) {
	var err error
	nopCache := cache.NewNopDecisionCache()
	sampledDecisions := nopCache
	nonSampledDecisions := nopCache
	if cfg.DecisionCache.SampledCacheSize > 0 {
		sampledDecisions, err = cache.NewLRUDecisionCache(cfg.DecisionCache.SampledCacheSize)
		if err != nil {
			return nil, err
		}
	}
	if cfg.DecisionCache.NonSampledCacheSize > 0 {
		nonSampledDecisions, err = cache.NewLRUDecisionCache(cfg.DecisionCache.NonSampledCacheSize)
		if err != nil {
			return nil, err
		}
	}

	tsp := &tailSamplingSpanProcessor{
		ctx:                ctx,
		cfg:                cfg,
		set:                set,
		telemetry:          shared.telemetry,
		tracer:             shared.tracer,
		nextConsumer:       nextConsumer,
		sampledIDCache:     sampledDecisions,
		nonSampledIDCache:  nonSampledDecisions,
		logger:             set.Logger,
		idToTrace:          make(map[pcommon.TraceID]*TraceData),
		deleteTraceQueue:   list.New(),
		sampleOnFirstMatch: cfg.SampleOnFirstMatch,
		blockOnOverflow:    cfg.BlockOnOverflow,
		maxTraceSizeBytes:  cfg.MaximumTraceSizeBytes,
		tracesOnMemory:     shared.tracesOnMemory,
		// Similar to the id batcher, allow a batch per CPU to be buffered before blocking ConsumeTraces.
		workChan: make(chan []traceBatch, runtime.NumCPU()),
		slots:    make(chan struct{}, runtime.NumCPU()),
		// We need to buffer one new policy command/size update so that external callers can
		// queue up new policies without blocking on the ticker.
		newPolicyChan:    make(chan newPolicyCmd, 1),
		newTraceSizeChan: make(chan uint64, 1),
	}

	for _, opt := range cfg.Options {
		opt(tsp)
	}

	if tsp.tickerFrequency == 0 {
		tsp.tickerFrequency = time.Second
	}

	return tsp, nil
}

// Start is invoked during service startup.
func (tsp *tailSamplingSpanProcessor) Start(_ context.Context, host component.Host) error {
	tsp.host = host
	if tsp.sampleOnFirstMatch && tsp.useTracestate {
		tsp.logger.Warn("sample_on_first_match is enabled together with the tracestate feature gate; " +
			"the reported sampling threshold is only correct if no policy after an earlier match " +
			"could ever report a smaller (less strict) threshold for the same trace, since " +
			"sample_on_first_match stops evaluating policies at the first match")
	}
	if tsp.cfg.TailStorageID != nil {
		tailStorageExt, err := tailStorageExtension(host, *tsp.cfg.TailStorageID)
		if err != nil {
			return err
		}
		tsp.tailStorage = tailStorageExt
	} else {
		tsp.tailStorage = tailstorageextension.NewInMemoryTailStorage()
	}
	policies, err := tsp.loadSamplingPolicies(host, tsp.cfg.PolicyCfgs)
	if err != nil {
		return err
	}

	// If the policies are not set, set them. This is only for testing purposes,
	// so that withPolicies can inject custom policies.
	if tsp.policies == nil {
		tsp.policies = policies
	}

	if tsp.decisionBatcher == nil {
		// this will start a goroutine in the background, so we run it only if everything went
		// well in creating the policies, and only when the processor starts.
		numDecisionBatches := math.Max(1, tsp.cfg.DecisionWait.Seconds())
		idBatcher, err := idbatcher.New(uint64(numDecisionBatches), tsp.cfg.ExpectedNewTracesPerSec)
		if err != nil {
			return err
		}
		tsp.decisionBatcher = idBatcher
	}

	tsp.doneChan = make(chan struct{})
	go tsp.loop()
	return nil
}

func (tsp *tailSamplingSpanProcessor) SetSamplingPolicy(cfgs []PolicyCfg) {
	policies, err := tsp.loadSamplingPolicies(tsp.host, cfgs)
	if err != nil {
		tsp.logger.Error("Failed to load sampling policies", zap.Error(err))
		return
	}
	tsp.newPolicyChan <- newPolicyCmd{policies: policies}
}

func (tsp *tailSamplingSpanProcessor) loadSamplingPolicies(host component.Host, cfgs []PolicyCfg) ([]*policy, error) {
	telemetrySettings := tsp.set.TelemetrySettings
	componentID := tsp.set.ID.Name()

	cLen := len(cfgs)
	policies := make([]*policy, 0, cLen)
	dropPolicies := make([]*policy, 0, cLen)
	policyNames := make(map[string]struct{}, cLen)

	for i := range cfgs {
		cfg := cfgs[i]
		if cfg.Name == "" {
			return nil, errors.New("policy name cannot be empty")
		}

		if _, exists := policyNames[cfg.Name]; exists {
			return nil, fmt.Errorf("duplicate policy name %q", cfg.Name)
		}
		policyNames[cfg.Name] = struct{}{}

		eval, err := getPolicyEvaluator(telemetrySettings, &cfg, extensions(host))
		if err != nil {
			return nil, fmt.Errorf("failed to create policy evaluator for %q: %w", cfg.Name, err)
		}
		if tsp.cfg.SamplingStrategy == samplingStrategySpanIngest && eval.IsStateful() {
			return nil, fmt.Errorf("sampling_strategy %q requires all policies to be stateless, but policy %q is stateful", tsp.cfg.SamplingStrategy, cfg.Name)
		}

		uniquePolicyName := cfg.Name
		if componentID != "" {
			uniquePolicyName = fmt.Sprintf("%s.%s", componentID, cfg.Name)
		}

		p := &policy{
			name:      cfg.Name,
			evaluator: samplingpolicy.AsThresholdEvaluator(eval),
			attribute: metric.WithAttributes(attribute.String("policy", uniquePolicyName)),
			isDrop:    cfg.Type == Drop,
		}

		if p.isDrop {
			dropPolicies = append(dropPolicies, p)
		} else {
			policies = append(policies, p)
		}
	}
	// Dropped decision takes precedence over all others, therefore we evaluate them first.
	return slices.Concat(dropPolicies, policies), nil
}

func (tsp *tailSamplingSpanProcessor) SetMaximumTraceSizeBytes(size uint64) {
	tsp.newTraceSizeChan <- size
}

// traceBatch contains all spans from a single batch for a single trace.
type traceBatch struct {
	id        pcommon.TraceID
	hasRoot   bool
	rss       ptrace.ResourceSpans
	spanCount int64
}

type newPolicyCmd struct {
	policies []*policy
}

var (
	attrDecisionSampled    = metric.WithAttributes(attribute.String("sampled", "true"), attribute.String("decision", "sampled"))
	attrDecisionNotSampled = metric.WithAttributes(attribute.String("sampled", "false"), attribute.String("decision", "not_sampled"))
	attrDecisionDropped    = metric.WithAttributes(attribute.String("sampled", "false"), attribute.String("decision", "dropped"))
	decisionToAttributes   = map[samplingpolicy.Decision]metric.MeasurementOption{
		samplingpolicy.Sampled:    attrDecisionSampled,
		samplingpolicy.NotSampled: attrDecisionNotSampled,
		//nolint:staticcheck // SA1019: Use of inverted decisions until they are fully removed.
		samplingpolicy.InvertNotSampled: attrDecisionNotSampled,
		//nolint:staticcheck // SA1019: Use of inverted decisions until they are fully removed.
		samplingpolicy.InvertSampled: attrDecisionSampled,
		samplingpolicy.Dropped:       attrDecisionDropped,
	}

	attrSampledTrue  = metric.WithAttributes(attribute.String("sampled", "true"))
	attrSampledFalse = metric.WithAttributes(attribute.String("sampled", "false"))
)

type Option func(*tailSamplingSpanProcessor)

// WithSampledDecisionCache sets the cache which the processor uses to store recently sampled trace IDs.
// When num_shards is greater than 1 the same cache instance is shared by all
// shards and must be safe for concurrent use.
func WithSampledDecisionCache(c cache.Cache) Option {
	return func(tsp *tailSamplingSpanProcessor) {
		tsp.sampledIDCache = c
	}
}

// WithNonSampledDecisionCache sets the cache which the processor uses to store recently non-sampled trace IDs.
// When num_shards is greater than 1 the same cache instance is shared by all
// shards and must be safe for concurrent use.
func WithNonSampledDecisionCache(c cache.Cache) Option {
	return func(tsp *tailSamplingSpanProcessor) {
		tsp.nonSampledIDCache = c
	}
}

// WithSampledHooks sets hooks to be called when a trace is sampled.
func WithSampledHooks(hooks ...DecisionHook) Option {
	return func(tsp *tailSamplingSpanProcessor) {
		tsp.sampledHooks = hooks
	}
}

// WithNonSampledHooks sets hooks to be called when a trace is not sampled.
func WithNonSampledHooks(hooks ...DecisionHook) Option {
	return func(tsp *tailSamplingSpanProcessor) {
		tsp.nonSampledHooks = hooks
	}
}

func withRecordPolicy() Option {
	return func(tsp *tailSamplingSpanProcessor) {
		tsp.recordPolicy = true
	}
}

func withUseTracestate() Option {
	return func(tsp *tailSamplingSpanProcessor) {
		tsp.useTracestate = true
	}
}

func getPolicyEvaluator(settings component.TelemetrySettings, cfg *PolicyCfg, policyExtensions map[string]samplingpolicy.Extension) (samplingpolicy.Evaluator, error) {
	switch cfg.Type {
	case Composite:
		return getNewCompositePolicy(settings, &cfg.CompositeCfg, policyExtensions)
	case And:
		return getNewAndPolicy(settings, &cfg.AndCfg, policyExtensions)
	case Not:
		return getNewNotPolicy(settings, &cfg.NotCfg, policyExtensions)
	case Drop:
		return getNewDropPolicy(settings, &cfg.DropCfg, policyExtensions)
	default:
		return getSharedPolicyEvaluator(settings, &cfg.sharedPolicyCfg, policyExtensions)
	}
}

func getSharedPolicyEvaluator(settings component.TelemetrySettings, cfg *sharedPolicyCfg, policyExtensions map[string]samplingpolicy.Extension) (samplingpolicy.Evaluator, error) {
	settings.Logger = settings.Logger.With(zap.Any("policy", cfg.Type))

	switch cfg.Type {
	case AlwaysSample:
		return sampling.NewAlwaysSample(settings), nil
	case Latency:
		lfCfg := cfg.LatencyCfg
		return sampling.NewLatency(settings, lfCfg.ThresholdMs, lfCfg.UpperThresholdMs), nil
	case NumericAttribute:
		nafCfg := cfg.NumericAttributeCfg
		var minValuePtr, maxValuePtr *int64
		if nafCfg.MinValue != 0 {
			minValuePtr = &nafCfg.MinValue
		}
		if nafCfg.MaxValue != 0 {
			maxValuePtr = &nafCfg.MaxValue
		}
		if minValuePtr == nil && maxValuePtr == nil {
			return nil, errors.New("numeric_attribute requires a non-zero min_value or max_value")
		}
		return sampling.NewNumericAttributeFilter(settings, nafCfg.Key, minValuePtr, maxValuePtr, nafCfg.InvertMatch), nil
	case Probabilistic:
		pCfg := cfg.ProbabilisticCfg
		return sampling.NewProbabilisticSampler(settings, pCfg.HashSalt, pCfg.SamplingPercentage), nil
	case StringAttribute:
		safCfg := cfg.StringAttributeCfg
		return sampling.NewStringAttributeFilter(settings, safCfg.Key, safCfg.Values, safCfg.EnabledRegexMatching, safCfg.CacheMaxSize, safCfg.InvertMatch)
	case StatusCode:
		scfCfg := cfg.StatusCodeCfg
		return sampling.NewStatusCodeFilter(settings, scfCfg.StatusCodes)
	case RateLimiting:
		rlfCfg := cfg.RateLimitingCfg
		if rlfCfg.BurstCapacity > 0 {
			return sampling.NewRateLimitingWithBurstCapacity(settings, rlfCfg.SpansPerSecond, rlfCfg.BurstCapacity), nil
		}
		return sampling.NewRateLimiting(settings, rlfCfg.SpansPerSecond), nil
	case BytesLimiting:
		blfCfg := cfg.BytesLimitingCfg
		if blfCfg.BurstCapacity > 0 {
			return sampling.NewBytesLimitingWithBurstCapacity(settings, blfCfg.BytesPerSecond, blfCfg.BurstCapacity), nil
		}
		return sampling.NewBytesLimiting(settings, blfCfg.BytesPerSecond), nil
	case SpanCount:
		spCfg := cfg.SpanCountCfg
		return sampling.NewSpanCount(settings, spCfg.MinSpans, spCfg.MaxSpans), nil
	case TraceState:
		tsfCfg := cfg.TraceStateCfg
		return sampling.NewTraceStateFilter(settings, tsfCfg.Key, tsfCfg.Values), nil
	case BooleanAttribute:
		bafCfg := cfg.BooleanAttributeCfg
		return sampling.NewBooleanAttributeFilter(settings, bafCfg.Key, bafCfg.Value, bafCfg.InvertMatch), nil
	case OTTLCondition:
		ottlfCfg := cfg.OTTLConditionCfg
		return sampling.NewOTTLConditionFilter(settings, ottlfCfg.SpanConditions, ottlfCfg.SpanEventConditions, ottlfCfg.ErrorMode)
	case TraceFlags:
		return sampling.NewTraceFlags(settings), nil
	default:
		t := string(cfg.Type)
		extension, ok := policyExtensions[t]
		if ok {
			evaluator, err := extension.NewEvaluator(cfg.Name, cfg.ExtensionCfg[t])
			if err != nil {
				return nil, fmt.Errorf("unable to load extension %s: %w", t, err)
			}
			return evaluator, nil
		}

		return nil, fmt.Errorf("unknown sampling policy type %s", cfg.Type)
	}
}

type policyDecisionMetrics struct {
	tracesSampled int
	spansSampled  int64
	bytesSampled  int64
}

type policyEvaluationMetrics struct {
	idNotFoundOnMapCount, evaluateErrorCount, decisionSampled, decisionNotSampled, decisionDropped int64
	tracesSampledByPolicyDecision                                                                  []map[samplingpolicy.Decision]policyDecisionMetrics
	cumulativeExecutionTime                                                                        []perPolicyExecutionTime
}

// perPolicyExecutionTime is a struct for holding the cumulative execution time
// and number of executions of a policy. This is an optimization to avoid
// instrumentation overhead in the decision making loop.
type perPolicyExecutionTime struct {
	executionTime  time.Duration
	executionCount int64
}

func newPolicyEvaluationMetrics(numPolicies int) *policyEvaluationMetrics {
	tracesSampledByPolicyDecision := make([]map[samplingpolicy.Decision]policyDecisionMetrics, numPolicies)
	for i := range tracesSampledByPolicyDecision {
		tracesSampledByPolicyDecision[i] = make(map[samplingpolicy.Decision]policyDecisionMetrics)
	}
	return &policyEvaluationMetrics{
		tracesSampledByPolicyDecision: tracesSampledByPolicyDecision,
		cumulativeExecutionTime:       make([]perPolicyExecutionTime, numPolicies),
	}
}

func (m *policyEvaluationMetrics) addDecision(policyIndex int, decision samplingpolicy.Decision, spansSampled, bytesSampled int64) {
	stats := m.tracesSampledByPolicyDecision[policyIndex][decision]
	stats.tracesSampled++
	stats.spansSampled += spansSampled
	stats.bytesSampled += bytesSampled
	m.tracesSampledByPolicyDecision[policyIndex][decision] = stats
}

func (m *policyEvaluationMetrics) addDecisionTime(policyIndex int, decisionTime time.Duration) {
	perPolicyExecutionTime := m.cumulativeExecutionTime[policyIndex]
	perPolicyExecutionTime.executionTime += decisionTime
	perPolicyExecutionTime.executionCount++
	m.cumulativeExecutionTime[policyIndex] = perPolicyExecutionTime
}

func (tsp *tailSamplingSpanProcessor) recordPerPolicyEvaluationMetrics(metrics *policyEvaluationMetrics) {
	for i, p := range tsp.policies {
		for decision, stats := range metrics.tracesSampledByPolicyDecision[i] {
			tsp.telemetry.ProcessorTailSamplingCountTracesSampled.Add(tsp.ctx, int64(stats.tracesSampled), p.attribute, decisionToAttributes[decision])
			if telemetry.IsMetricStatCountSpansSampledEnabled() {
				tsp.telemetry.ProcessorTailSamplingCountSpansSampled.Add(tsp.ctx, stats.spansSampled, p.attribute, decisionToAttributes[decision])
			}
			if telemetry.IsMetricStatCountBytesSampledEnabled() {
				tsp.telemetry.ProcessorTailSamplingCountBytesSampled.Add(tsp.ctx, stats.bytesSampled, p.attribute, decisionToAttributes[decision])
			}
		}
		tsp.telemetry.ProcessorTailSamplingSamplingPolicyExecutionTimeSum.Add(tsp.ctx, metrics.cumulativeExecutionTime[i].executionTime.Microseconds(), p.attribute)
		tsp.telemetry.ProcessorTailSamplingSamplingPolicyExecutionCount.Add(tsp.ctx, metrics.cumulativeExecutionTime[i].executionCount, p.attribute)
	}
}

func (tsp *tailSamplingSpanProcessor) recordImmediateDecisionMetrics(decision samplingpolicy.Decision, metrics *policyEvaluationMetrics, evaluationLatency time.Duration) {
	tsp.telemetry.ProcessorTailSamplingSamplingDecisionTimerLatency.Record(tsp.ctx, evaluationLatency.Milliseconds())
	tsp.telemetry.ProcessorTailSamplingSamplingPolicyEvaluationError.Add(tsp.ctx, metrics.evaluateErrorCount)

	if attrs, ok := decisionToAttributes[decision]; ok {
		tsp.telemetry.ProcessorTailSamplingGlobalCountTracesSampled.Add(tsp.ctx, 1, attrs)
	}

	tsp.recordPerPolicyEvaluationMetrics(metrics)
}

func (tsp *tailSamplingSpanProcessor) loop() {
	ticker := time.NewTicker(tsp.tickerFrequency)
	defer ticker.Stop()
	defer close(tsp.doneChan)
	for tsp.iter(ticker.C, tsp.workChan) {
	}
}

func (tsp *tailSamplingSpanProcessor) iter(tickChan <-chan time.Time, workChan <-chan []traceBatch) bool {
	select {
	case <-tsp.ctx.Done():
		// If the context is done then we can't send anything anymore so just exit.
		return false
	case batch, ok := <-workChan:
		if ok {
			tsp.releaseSlot()
		}
		// No more traces to process as we are shutting down. Clear the queue and make decisions for all batches based on the current data.
		if !ok {
			// Stop the batcher so that we can read all batches without creating new ones.
			tsp.decisionBatcher.Stop()

			// Do the best decision we can for any traces we have already ingested unless a user wants to drop them.
			if !tsp.cfg.DropPendingTracesOnShutdown {
				for tsp.samplingPolicyOnTick() {
				}
			}
			return false
		}

		// Drain any pending configuration updates before processing the batch.
		// Go's select is non-deterministic, so when both workChan and a config
		// update channel are ready simultaneously, the workChan case may be
		// selected before the config update is applied. By draining config
		// channels here (non-blocking), we ensure that calls like
		// SetMaximumTraceSizeBytes or SetSamplingPolicy are always reflected
		// before the incoming traces are evaluated against them.
		select {
		case cmd := <-tsp.newPolicyChan:
			tsp.policies = cmd.policies
			tsp.logger.Debug("New policies loaded", zap.Int("policies.len", len(tsp.policies)))
		default:
		}
		select {
		case maxTraceSize := <-tsp.newTraceSizeChan:
			tsp.maxTraceSizeBytes = maxTraceSize
			tsp.logger.Debug("New maximum trace size loaded", zap.Uint64("size", maxTraceSize))
		default:
		}

		for _, trace := range batch {
			// Short circuit if the trace has already been sampled or dropped.
			if tsp.processCachedTrace(trace.id, trace.rss, trace.spanCount) {
				continue
			}

			_, ok = tsp.idToTrace[trace.id]
			if !ok && uint64(len(tsp.idToTrace)) >= tsp.cfg.NumTraces {
				tsp.waitForSpace(tickChan)
			}

			tsp.processTrace(trace.id, trace.rss, trace.spanCount, trace.hasRoot)
		}
	case cmd := <-tsp.newPolicyChan:
		tsp.policies = cmd.policies
		tsp.logger.Debug("New policies loaded", zap.Int("policies.len", len(tsp.policies)))
	case maxTraceSize := <-tsp.newTraceSizeChan:
		tsp.maxTraceSizeBytes = maxTraceSize
		tsp.logger.Debug("New maximum trace size loaded", zap.Uint64("size", maxTraceSize))
	case <-tickChan:
		tsp.samplingPolicyOnTick()
	case tickChan := <-tsp.tickChan:
		tsp.samplingPolicyOnTick()
		tickChan <- struct{}{}
	}
	return true
}

// processCachedTrace checks if a given trace has already been sampled (or
// dropped) and forwards the span appropriately. It returns true if the trace
// was cached and false if regular processing must be done.
func (tsp *tailSamplingSpanProcessor) processCachedTrace(traceID pcommon.TraceID, rss ptrace.ResourceSpans, spanCount int64) bool {
	if metadata, ok := tsp.sampledIDCache.Get(traceID); ok {
		tsp.logger.Debug("Trace ID is in the sampled cache", zap.Stringer("id", traceID))
		traceTd := ptrace.NewTraces()
		appendToTraces(traceTd, rss)
		if tsp.recordPolicy {
			if metadata.PolicyName != "" {
				sampling.SetAttrOnScopeSpans(traceTd, "tailsampling.policy", metadata.PolicyName)
			}
			sampling.SetBoolAttrOnScopeSpans(traceTd, "tailsampling.cached_decision", true)
		}
		if tsp.useTracestate {
			sampling.WriteEffectiveThreshold(tsp.ctx, traceTd, metadata.Threshold, tsp.telemetry.ProcessorTailSamplingCountSpansWithUnparseableTracestate)
		}
		tsp.forwardSpans(tsp.ctx, traceTd)
		tsp.telemetry.ProcessorTailSamplingEarlyReleasesFromCacheDecision.
			Add(tsp.ctx, spanCount, attrSampledTrue)
		return true
	}

	if _, ok := tsp.nonSampledIDCache.Get(traceID); ok {
		tsp.logger.Debug("Trace ID is in the non-sampled cache", zap.Stringer("id", traceID))
		tsp.telemetry.ProcessorTailSamplingEarlyReleasesFromCacheDecision.
			Add(tsp.ctx, spanCount, attrSampledFalse)
		return true
	}

	return false
}

// waitForSpace blocks until space is available. Depending on configuration,
// this might immediately drop data or wait until the sampler tick frees space.
func (tsp *tailSamplingSpanProcessor) waitForSpace(tickChan <-chan time.Time) {
	if tsp.blockOnOverflow {
		// Ticks are not guaranteed to drop data, since they may process an
		// empty batch. We loop until we have space for a new trace.
		for uint64(len(tsp.idToTrace)) >= tsp.cfg.NumTraces {
			// Recursively iter with a nil workChan to wait for space.
			tsp.iter(tickChan, nil)
		}
		return
	}

	front := tsp.deleteTraceQueue.Front()
	if front == nil {
		// This should be impossible.
		tsp.logger.Error("deleteTraceQueue is empty, but we're waiting for space. This is a bug!")
		return
	}
	if traceID, ok := front.Value.(pcommon.TraceID); !ok || !tsp.dropTrace(traceID, time.Now()) {
		// Somehow the trace was already removed from idToTrace, but not the
		// queue. Drop the element to avoid an infinite loop.
		tsp.deleteTraceQueue.Remove(front)
	}
}

// evaluateDropPolicies evaluates the drop-policy prefix of tsp.policies
// once and returns the policy that dropped the trace, or nil.
func (tsp *tailSamplingSpanProcessor) evaluateDropPolicies(ctx context.Context, numDropPolicies int, id pcommon.TraceID, td *samplingpolicy.TraceData, metrics *policyEvaluationMetrics) *policy {
	for i := range numDropPolicies {
		p := tsp.policies[i]
		startTime := time.Now()
		decision, err := p.evaluator.Evaluate(ctx, id, td)
		metrics.addDecisionTime(i, time.Since(startTime))
		if err != nil {
			metrics.evaluateErrorCount++
			tsp.logger.Debug("Sampling policy error", zap.Error(err))
			continue
		}
		metrics.addDecision(i, decision, td.SpanCount, int64(td.SizeBytes))
		if decision == samplingpolicy.Dropped {
			return p
		}
	}
	return nil
}

// tickCandidate is a trace resolved once per tick: its spans have been taken
// from storage and it is ready for a decision. Batch-aware policies (see
// runBatchPolicies) and the per-trace decision loop in samplingPolicyOnTick
// both work from this same resolved list, so a trace's spans are taken from
// storage exactly once per tick regardless of how many policies look at it.
type tickCandidate struct {
	id    pcommon.TraceID
	trace *TraceData
	data  *samplingpolicy.TraceData
}

// runBatchPolicies runs any BatchEvaluator policies (e.g. rate_limiting or
// bytes_limiting with the tracestate gate on) over candidates, which must
// already exclude dropped traces. A no-op if no policy is batch-aware.
func (tsp *tailSamplingSpanProcessor) runBatchPolicies(ctx context.Context, candidates []tickCandidate) {
	var batchPolicies []sampling.BatchEvaluator
	for _, p := range tsp.policies {
		if be, ok := p.evaluator.(sampling.BatchEvaluator); ok {
			batchPolicies = append(batchPolicies, be)
		}
	}
	if len(batchPolicies) == 0 {
		return
	}

	items := make([]*samplingpolicy.TraceData, len(candidates))
	for i, c := range candidates {
		items[i] = c.data
	}
	for _, be := range batchPolicies {
		be.CalculateThreshold(ctx, items)
	}
}

// takeAll takes the spans of every trace ID from tail storage, in one call
// when the storage implements BatchTailStorage and one Take per ID otherwise.
func (tsp *tailSamplingSpanProcessor) takeAll(ids []pcommon.TraceID) ([]ptrace.Traces, []error) {
	if bs, ok := tsp.tailStorage.(tailstorageextension.BatchTailStorage); ok {
		return bs.TakeMany(ids)
	}
	out := make([]ptrace.Traces, len(ids))
	errs := make([]error, len(ids))
	for i, id := range ids {
		out[i], errs[i] = tsp.tailStorage.Take(id)
	}
	return out, errs
}

// samplingPolicyOnTick takes the next batch and process all traces in that batch. Returns if there are more batches in the batcher.
func (tsp *tailSamplingSpanProcessor) samplingPolicyOnTick() bool {
	tsp.logger.Debug("Sampling Policy Evaluation ticked")

	metrics := newPolicyEvaluationMetrics(len(tsp.policies))
	startTime := time.Now()
	globalTracesSampledByDecision := make(map[samplingpolicy.Decision]int64)

	batch, hasMore := tsp.decisionBatcher.CloseCurrentAndTakeFirstBatch()
	batchLen := len(batch)
	var span trace.Span
	ctx := context.Background()
	if batchLen > 0 {
		ctx, span = tsp.tracer.Start(ctx, "tailsampling.samplingPolicyOnTick")
		defer span.End()
	}

	// Resolve every trace due a decision this tick, taking its spans from
	// storage once. In span-ingest mode, tick is a terminal cleanup path
	// instead: finalize any still-pending trace as implicit not sampled
	// without policy evaluation, so no candidate is collected for it.
	candidates := make([]tickCandidate, 0, batchLen)
	type pendingTake struct {
		id    pcommon.TraceID
		trace *TraceData
	}
	pending := make([]pendingTake, 0, batchLen)
	for id := range batch {
		trace, ok := tsp.idToTrace[id]
		if !ok {
			metrics.idNotFoundOnMapCount++
			continue
		}
		// A decision was already made, no need to do it again. This happens
		// when no decision cache is used and a trace was processed both due to
		// a root span trigger and after decision_wait.
		if trace.FinalDecision != samplingpolicy.Unspecified {
			continue
		}

		if tsp.cfg.SamplingStrategy == samplingStrategySpanIngest {
			trace.decisionTime = time.Now()
			trace.FinalDecision = samplingpolicy.NotSampled
			globalTracesSampledByDecision[samplingpolicy.NotSampled]++
			metrics.decisionNotSampled++
			tsp.releaseNotSampledTrace(id, trace)
			// releaseNotSampledTrace only evicts the trace from memory and
			// storage (via dropTrace) on a decision cache hit; with NopCache
			// that never happens, leaking idToTrace, deleteTraceQueue and the
			// tailStorage entry. Since the tick is terminal for the trace, drop
			// it unconditionally. dropTrace is idempotent, so the eviction
			// already performed by releaseNotSampledTrace when a cache is
			// configured is harmless.
			tsp.dropTrace(id, trace.decisionTime)
			continue
		}

		pending = append(pending, pendingTake{id: id, trace: trace})
	}

	ids := make([]pcommon.TraceID, len(pending))
	for i, p := range pending {
		ids[i] = p.id
	}
	allSpans, takeErrs := tsp.takeAll(ids)
	for i, p := range pending {
		if err := takeErrs[i]; err != nil {
			tsp.logger.Error("Failed to retrieve trace from tail storage", zap.Error(err))
			// Take failures are terminal for this trace: storage may already have
			// deleted or otherwise invalidated the spilled batches. Keep going
			// without eviction would leave idToTrace / deleteTraceQueue stranded.
			tsp.dropTrace(p.id, time.Now())
			continue
		}
		if allSpans[i].ResourceSpans().Len() == 0 {
			metrics.idNotFoundOnMapCount++
			continue
		}

		candidates = append(candidates, tickCandidate{
			id:    p.id,
			trace: p.trace,
			data: &samplingpolicy.TraceData{
				SpanCount:       p.trace.SpanCount,
				SizeBytes:       p.trace.SizeBytes,
				ReceivedBatches: allSpans[i],
			},
		})
	}

	numDropPolicies := 0
	for _, p := range tsp.policies {
		if !p.isDrop {
			break
		}
		numDropPolicies++
	}

	// Resolve drop decisions before runBatchPolicies so dropped traces
	// don't affect a batch policy's threshold.
	notDropped := make([]tickCandidate, 0, len(candidates))
	for _, c := range candidates {
		p := tsp.evaluateDropPolicies(ctx, numDropPolicies, c.id, c.data, metrics)
		if p == nil {
			notDropped = append(notDropped, c)
			continue
		}
		c.trace.decisionTime = time.Now()
		metrics.decisionDropped++
		globalTracesSampledByDecision[samplingpolicy.Dropped]++
		c.trace.ReceivedBatches = c.data.ReceivedBatches
		c.trace.FinalDecision = samplingpolicy.Dropped
		c.trace.PolicyName = p.name
		tsp.releaseNotSampledTrace(c.id, c.trace)
		c.trace.ReceivedBatches = ptrace.NewTraces()
	}

	if tsp.useTracestate {
		tsp.runBatchPolicies(ctx, notDropped)
	}

	for _, c := range notDropped {
		c.trace.decisionTime = time.Now()
		decision, policyName, threshold := tsp.makeDecision(ctx, numDropPolicies, c.id, c.data, metrics)
		globalTracesSampledByDecision[decision]++
		// Keep release paths working with tail storage by attaching the
		// retrieved batches back to trace state for this decision.
		c.trace.ReceivedBatches = c.data.ReceivedBatches
		c.trace.FinalDecision = decision
		c.trace.FinalThreshold = threshold
		c.trace.PolicyName = policyName

		if decision == samplingpolicy.Sampled {
			tsp.releaseSampledTrace(ctx, c.id, c.trace)
		} else {
			tsp.releaseNotSampledTrace(c.id, c.trace)
		}

		// Sampled or not, remove the batches
		c.trace.ReceivedBatches = ptrace.NewTraces()
	}

	tsp.telemetry.ProcessorTailSamplingSamplingDecisionTimerLatency.Record(tsp.ctx, time.Since(startTime).Milliseconds())
	tsp.telemetry.ProcessorTailSamplingSamplingTracesOnMemory.Record(tsp.ctx, tsp.tracesOnMemory.Load())
	tsp.telemetry.ProcessorTailSamplingSamplingTraceDroppedTooEarly.Add(tsp.ctx, metrics.idNotFoundOnMapCount)
	tsp.telemetry.ProcessorTailSamplingSamplingPolicyEvaluationError.Add(tsp.ctx, metrics.evaluateErrorCount)

	for decision, count := range globalTracesSampledByDecision {
		tsp.telemetry.ProcessorTailSamplingGlobalCountTracesSampled.Add(tsp.ctx, count, decisionToAttributes[decision])
	}
	tsp.recordPerPolicyEvaluationMetrics(metrics)

	if span != nil && span.IsRecording() {
		span.SetAttributes(
			attribute.Int("batch.size", batchLen),
			attribute.Int("policy.count", len(tsp.policies)),
			attribute.Int64("policy.errors", metrics.evaluateErrorCount),
			attribute.Int64("decisions.sampled", metrics.decisionSampled),
			attribute.Int64("decisions.not_sampled", metrics.decisionNotSampled),
			attribute.Int64("decisions.dropped", metrics.decisionDropped),
		)
	}

	if metrics.evaluateErrorCount > 0 && span != nil && span.IsRecording() {
		span.SetStatus(codes.Error, fmt.Sprintf("%d policy evaluation errors", metrics.evaluateErrorCount))
	}

	tsp.logger.Debug("Sampling policy evaluation completed",
		zap.Int("batch.len", batchLen),
		zap.Int64("sampled", metrics.decisionSampled),
		zap.Int64("notSampled", metrics.decisionNotSampled),
		zap.Int64("dropped", metrics.decisionDropped),
		zap.Int64("droppedPriorToEvaluation", metrics.idNotFoundOnMapCount),
		zap.Int64("policyEvaluationErrors", metrics.evaluateErrorCount),
	)
	return hasMore
}

// makeDecision evaluates tsp.policies[numDropPolicies:], skipping a
// drop-policy prefix the caller already ruled out via evaluateDropPolicies.
func (tsp *tailSamplingSpanProcessor) makeDecision(ctx context.Context, numDropPolicies int, id pcommon.TraceID, traceData *samplingpolicy.TraceData, metrics *policyEvaluationMetrics) (samplingpolicy.Decision, string, pkgsampling.Threshold) {
	finalDecision := samplingpolicy.NotSampled
	// Decision is a small closed integer set. Indexing by it keeps
	// first-policy-wins as a nil check without allocating a map on every trace.
	var samplingDecisions [samplingpolicy.NumDecisions]*policy

	threshold := pkgsampling.Threshold{}
	haveThreshold := false

	for i := numDropPolicies; i < len(tsp.policies); i++ {
		p := tsp.policies[i]
		startTime := time.Now()
		decision, th, err := p.evaluator.EvaluateWithThreshold(ctx, id, traceData)
		metrics.addDecisionTime(i, time.Since(startTime))

		if err != nil {
			if samplingDecisions[samplingpolicy.Error] == nil {
				samplingDecisions[samplingpolicy.Error] = p
			}
			metrics.evaluateErrorCount++
			tsp.logger.Debug("Sampling policy error", zap.Error(err))
			continue
		}

		metrics.addDecision(i, decision, traceData.SpanCount, int64(traceData.SizeBytes))

		// Keep track of which policy was used so that we can understand which
		// policy sampled/dropped a span.
		if samplingDecisions[decision] == nil {
			samplingDecisions[decision] = p
		}

		if decision == samplingpolicy.Sampled {
			if !haveThreshold || pkgsampling.ThresholdLessThan(th, threshold) {
				threshold = th
				haveThreshold = true
				// Ensure we record the policy that will match the span's threshold.
				samplingDecisions[samplingpolicy.Sampled] = p
			}
		}

		// Break early if dropped. This can drastically reduce tick/decision latency.
		if decision == samplingpolicy.Dropped {
			break
		}
		// If sampleOnFirstMatch is enabled, make decision as soon as a policy matches
		if tsp.sampleOnFirstMatch && decision == samplingpolicy.Sampled {
			break
		}
	}

	var sampledPolicy *policy

	switch {
	case samplingDecisions[samplingpolicy.Dropped] != nil: // Dropped takes precedence
		finalDecision = samplingpolicy.Dropped
		sampledPolicy = samplingDecisions[samplingpolicy.Dropped]
	//nolint:staticcheck // SA1019: Use of inverted decisions until they are fully removed.
	case samplingDecisions[samplingpolicy.InvertNotSampled] != nil: // Then InvertNotSampled
		finalDecision = samplingpolicy.NotSampled
	case samplingDecisions[samplingpolicy.Sampled] != nil:
		finalDecision = samplingpolicy.Sampled
		sampledPolicy = samplingDecisions[samplingpolicy.Sampled]
	//nolint:staticcheck // SA1019: Use of inverted decisions until they are fully removed.
	case samplingDecisions[samplingpolicy.InvertSampled] != nil && samplingDecisions[samplingpolicy.NotSampled] == nil:
		finalDecision = samplingpolicy.Sampled
		//nolint:staticcheck // SA1019: Use of inverted decisions until they are fully removed.
		sampledPolicy = samplingDecisions[samplingpolicy.InvertSampled]
	}

	if tsp.recordPolicy && sampledPolicy != nil && finalDecision == samplingpolicy.Sampled {
		sampling.SetAttrOnScopeSpans(traceData.ReceivedBatches, "tailsampling.policy", sampledPolicy.name)
	}

	if finalDecision == samplingpolicy.Sampled && tsp.useTracestate {
		sampling.WriteEffectiveThreshold(ctx, traceData.ReceivedBatches, threshold, tsp.telemetry.ProcessorTailSamplingCountSpansWithUnparseableTracestate)
	}

	switch finalDecision {
	case samplingpolicy.Sampled:
		metrics.decisionSampled++
	case samplingpolicy.NotSampled:
		metrics.decisionNotSampled++
	case samplingpolicy.Dropped:
		metrics.decisionDropped++
	}

	return finalDecision, getPolicyName(sampledPolicy), threshold
}

// makeDecisionOnSpanIngest is used by span-ingest mode. It only returns
// terminal decisions at ingest time. All other outcomes remain pending.
func (tsp *tailSamplingSpanProcessor) makeDecisionOnSpanIngest(id pcommon.TraceID, trace *samplingpolicy.TraceData, metrics *policyEvaluationMetrics) (samplingpolicy.Decision, string, pkgsampling.Threshold) {
	ctx := context.Background()
	// Track whether a drop policy didn't match this batch. A drop policy
	// returning NotSampled means it didn't match these spans but could still
	// match future spans for this trace, so we must defer a Sampled decision
	// to avoid forwarding spans that should ultimately be dropped.
	dropPolicyPending := false
	for i, p := range tsp.policies {
		// If we have moved past all drop policies and one is pending there is
		// no use wasting work on evaluation when we can't sample the trace.
		if !p.isDrop && dropPolicyPending {
			break
		}

		startTime := time.Now()
		decision, th, err := p.evaluator.EvaluateWithThreshold(ctx, id, trace)
		metrics.addDecisionTime(i, time.Since(startTime))

		if err != nil {
			metrics.evaluateErrorCount++
			tsp.logger.Debug("Sampling policy error", zap.Error(err))
			continue
		}

		metrics.addDecision(i, decision, trace.SpanCount, int64(trace.SizeBytes))

		if decision == samplingpolicy.Dropped {
			metrics.decisionDropped++
			return samplingpolicy.Dropped, p.name, pkgsampling.AlwaysSampleThreshold
		}

		if p.isDrop {
			// Treat all other results as pending as the result could change.
			dropPolicyPending = true
			continue
		}

		// Since drop policies are always sorted to the top we know dropPolicyPending is accurate.
		if decision == samplingpolicy.Sampled && !dropPolicyPending {
			metrics.decisionSampled++
			if tsp.recordPolicy {
				sampling.SetAttrOnScopeSpans(trace.ReceivedBatches, "tailsampling.policy", p.name)
			}
			if tsp.useTracestate {
				sampling.WriteEffectiveThreshold(ctx, trace.ReceivedBatches, th, tsp.telemetry.ProcessorTailSamplingCountSpansWithUnparseableTracestate)
			}
			return samplingpolicy.Sampled, p.name, th
		}
	}
	return samplingpolicy.Pending, "", pkgsampling.AlwaysSampleThreshold
}

// splitResourceSpansByTrace moves rss into one exclusively owned ResourceSpans
// per trace ID, copying the resource and scopes only when traces share them.
// rss is consumed. Scopes are walked in order, so lastScope is enough to open
// dest scopes in first-seen order.
func splitResourceSpansByTrace(rss ptrace.ResourceSpans) []traceBatch {
	if batch, ok := moveSingleTrace(rss); ok {
		return []traceBatch{batch}
	}

	// Past this point rss is only consumed if it holds a span, because the
	// resource is moved when the first builder is created.
	srcScopes := rss.ScopeSpans()
	type builder struct {
		rs        ptrace.ResourceSpans
		destScope ptrace.ScopeSpans
		lastScope int // Last opened source scope for a dest (-1 until the first span)
		count     int64
		hasRoot   bool
	}
	builders := make(map[pcommon.TraceID]*builder)
	// resourceOwner is the first builder, which received the moved resource.
	var resourceOwner *builder
	builderFor := func(id pcommon.TraceID) *builder {
		b, ok := builders[id]
		if ok {
			return b
		}
		rs := ptrace.NewResourceSpans()
		if resourceOwner == nil {
			rss.Resource().MoveTo(rs.Resource())
		} else {
			resourceOwner.rs.Resource().CopyTo(rs.Resource())
		}
		rs.SetSchemaUrl(rss.SchemaUrl())
		b = &builder{rs: rs, lastScope: -1}
		builders[id] = b
		if resourceOwner == nil {
			resourceOwner = b
		}
		return b
	}

	for j := 0; j < srcScopes.Len(); j++ {
		srcScope := srcScopes.At(j)
		spans := srcScope.Spans()
		if spans.Len() == 0 {
			continue
		}

		if id, hasRoot, ok := singleTraceSpans(spans); ok {
			b := builderFor(id)
			b.count += int64(spans.Len())
			srcScope.MoveTo(b.rs.ScopeSpans().AppendEmpty())
			b.lastScope = j
			b.hasRoot = b.hasRoot || hasRoot
			continue
		}

		// scopeOwner is the first dest of this scope, which received the moved scope.
		var scopeOwner ptrace.ScopeSpans
		scopeOwned := false
		for k := 0; k < spans.Len(); k++ {
			span := spans.At(k)
			b := builderFor(span.TraceID())
			if b.lastScope != j {
				dest := b.rs.ScopeSpans().AppendEmpty()
				if scopeOwned {
					scopeOwner.Scope().CopyTo(dest.Scope())
				} else {
					srcScope.Scope().MoveTo(dest.Scope())
					scopeOwner, scopeOwned = dest, true
				}
				dest.SetSchemaUrl(srcScope.SchemaUrl())
				b.destScope = dest
				b.lastScope = j
			}
			destSpan := b.destScope.Spans().AppendEmpty()
			span.MoveTo(destSpan)
			b.count++
			if destSpan.ParentSpanID().IsEmpty() {
				b.hasRoot = true
			}
		}
	}

	batches := make([]traceBatch, 0, len(builders))
	for id, b := range builders {
		batches = append(batches, traceBatch{
			id:        id,
			hasRoot:   b.hasRoot,
			rss:       b.rs,
			spanCount: b.count,
		})
	}
	return batches
}

// moveSingleTrace moves rss into a new ResourceSpans if all its spans belong
// to one trace and no scope is empty, so that the result equals the general
// split. It reports false and leaves rss untouched otherwise.
func moveSingleTrace(rss ptrace.ResourceSpans) (traceBatch, bool) {
	scopes := rss.ScopeSpans()
	var (
		id      pcommon.TraceID
		count   int64
		hasRoot bool
	)
	for j := 0; j < scopes.Len(); j++ {
		spans := scopes.At(j).Spans()
		if spans.Len() == 0 {
			return traceBatch{}, false
		}
		scopeID, scopeHasRoot, ok := singleTraceSpans(spans)
		if !ok || (j > 0 && scopeID != id) {
			return traceBatch{}, false
		}
		id = scopeID
		hasRoot = hasRoot || scopeHasRoot
		count += int64(spans.Len())
	}
	if count == 0 {
		return traceBatch{}, false
	}
	rs := ptrace.NewResourceSpans()
	rss.MoveTo(rs)
	return traceBatch{id: id, hasRoot: hasRoot, rss: rs, spanCount: count}, true
}

// singleTraceSpans reports whether all of the (non-empty) spans belong to one
// trace, and returns that trace ID and whether one of the spans is a root.
func singleTraceSpans(spans ptrace.SpanSlice) (id pcommon.TraceID, hasRoot, ok bool) {
	id = spans.At(0).TraceID()
	for k := 0; k < spans.Len(); k++ {
		span := spans.At(k)
		if span.TraceID() != id {
			return pcommon.TraceID{}, false, false
		}
		if span.ParentSpanID().IsEmpty() {
			hasRoot = true
		}
	}
	return id, hasRoot, true
}

func (tsp *tailSamplingSpanProcessor) processTrace(id pcommon.TraceID, rss ptrace.ResourceSpans, spanCount int64, containsRootSpan bool) {
	currTime := time.Now()

	var newTraceIDs int64
	defer func() {
		// Need a closure here to delay evaluation of newTraceIDs.
		tsp.telemetry.ProcessorTailSamplingNewTraceIDReceived.Add(tsp.ctx, newTraceIDs)
	}()

	actualData, ok := tsp.idToTrace[id]
	if !ok {
		actualData = &TraceData{
			arrivalTime: currTime,
			TraceData: samplingpolicy.TraceData{
				SpanCount:       spanCount,
				ReceivedBatches: ptrace.NewTraces(),
			},
		}

		tsp.idToTrace[id] = actualData
		tsp.tracesOnMemory.Add(1)

		newTraceIDs++
		actualData.batchID = tsp.decisionBatcher.AddToCurrentBatch(id)

		if !tsp.blockOnOverflow {
			actualData.deleteElement = tsp.deleteTraceQueue.PushBack(id)
		}
	} else {
		actualData.SpanCount += spanCount
	}
	if containsRootSpan && tsp.cfg.DecisionWaitAfterRootReceived > 0 {
		actualData.batchID = tsp.decisionBatcher.MoveToEarlierBatch(id, actualData.batchID, uint64(tsp.cfg.DecisionWaitAfterRootReceived.Seconds()))
	}

	finalDecision := actualData.FinalDecision

	// ResourceSpansSize walks the proto tree. SizeBytes is only needed to drop
	// oversized traces or to record count_bytes_sampled. That metric is behind
	// an alpha feature gate (off by default) because proto-sizing every batch
	// is expensive, so skip the walk unless a size limit or the gate is on.
	if tsp.maxTraceSizeBytes > 0 || telemetry.IsMetricStatCountBytesSampledEnabled() {
		var m ptrace.ProtoMarshaler
		actualData.SizeBytes += uint64(m.ResourceSpansSize(rss))
	}

	if finalDecision == samplingpolicy.Unspecified &&
		tsp.maxTraceSizeBytes > 0 &&
		actualData.SizeBytes > tsp.maxTraceSizeBytes {
		tsp.telemetry.ProcessorTailSamplingTracesDroppedTooLarge.Add(tsp.ctx, 1)
		actualData.FinalDecision = samplingpolicy.NotSampled
		// Since we are not in a normal decision flow when dropping large traces, also be sure to remove it from the batcher.
		tsp.decisionBatcher.RemoveFromBatch(id, actualData.batchID)
		tsp.releaseNotSampledTrace(id, actualData)
		return
	}

	if finalDecision == samplingpolicy.Unspecified {
		if tsp.cfg.SamplingStrategy == samplingStrategySpanIngest {
			metrics := newPolicyEvaluationMetrics(len(tsp.policies))
			evaluationStart := time.Now()
			actualData.decisionTime = evaluationStart
			// Build an isolated one-batch trace view for ingest-time evaluation
			// using moves to avoid deep-copying span data.
			spanIngestTraceData := samplingpolicy.TraceData{
				SpanCount:       actualData.SpanCount,
				SizeBytes:       actualData.SizeBytes,
				ReceivedBatches: ptrace.NewTraces(),
			}
			appendToTraces(spanIngestTraceData.ReceivedBatches, rss)
			decision, policyName, threshold := tsp.makeDecisionOnSpanIngest(id, &spanIngestTraceData, metrics)
			tsp.recordImmediateDecisionMetrics(decision, metrics, time.Since(evaluationStart))

			if decision == samplingpolicy.Sampled || decision == samplingpolicy.Dropped {
				// Release all accumulated spans (prior pending batches + current batch)
				// without writing the current batch to storage first.
				merged := ptrace.NewTraces()
				allSpans, err := tsp.tailStorage.Take(id)
				if err != nil {
					tsp.logger.Error("Failed to retrieve trace from tail storage", zap.Error(err))
					tsp.dropTrace(id, time.Now())
					return
				}
				appendAllTraces(merged, allSpans)
				appendAllTraces(merged, spanIngestTraceData.ReceivedBatches)
				actualData.ReceivedBatches = merged

				actualData.FinalDecision = decision
				actualData.PolicyName = policyName
				if decision == samplingpolicy.Sampled {
					actualData.FinalThreshold = threshold
					tsp.releaseSampledTrace(tsp.ctx, id, actualData)
				} else {
					tsp.releaseNotSampledTrace(id, actualData)
				}
			} else {
				// Persist current batch for pending traces.
				if err := tsp.tailStorage.Append(id, spanIngestTraceData.ReceivedBatches); err != nil {
					tsp.logger.Error("Failed to append trace to tail storage", zap.Error(err))
				}
			}
			return
		}

		// If the final decision hasn't been made, add the new spans to the
		// existing trace.
		traceTd := ptrace.NewTraces()
		appendToTraces(traceTd, rss)
		if err := tsp.tailStorage.Append(id, traceTd); err != nil {
			tsp.logger.Error("Failed to append trace to tail storage", zap.Error(err))
		}
		return
	}

	switch finalDecision {
	case samplingpolicy.Sampled:
		traceTd := ptrace.NewTraces()
		appendToTraces(traceTd, rss)
		if tsp.useTracestate {
			sampling.WriteEffectiveThreshold(tsp.ctx, traceTd, actualData.FinalThreshold, tsp.telemetry.ProcessorTailSamplingCountSpansWithUnparseableTracestate)
		}
		tsp.forwardSpans(tsp.ctx, traceTd)
	case samplingpolicy.NotSampled:
		// TODO: I don't think this is correct? If it isn't sampled shouldn't we just do nothing?
		tsp.releaseNotSampledTrace(id, actualData)
	default:
		tsp.logger.Warn("Unexpected sampling decision", zap.Int("decision", int(finalDecision)))
	}

	if !actualData.decisionTime.IsZero() {
		tsp.telemetry.ProcessorTailSamplingSamplingLateSpanAge.Record(tsp.ctx, int64(time.Since(actualData.decisionTime)/time.Second))
	}
}

func extensions(host component.Host) map[string]samplingpolicy.Extension {
	if host == nil {
		return nil
	}
	extensions := host.GetExtensions()
	scoped := map[string]samplingpolicy.Extension{}
	for id, ext := range extensions {
		evaluator, ok := ext.(samplingpolicy.Extension)
		if ok {
			scoped[id.String()] = evaluator
		}
	}
	return scoped
}

func tailStorageExtension(host component.Host, storageID component.ID) (tailstorageextension.TailStorage, error) {
	if host == nil {
		return nil, errors.New("tail storage extension configured but host is nil")
	}
	extension, ok := host.GetExtensions()[storageID]
	if !ok {
		return nil, fmt.Errorf("tail storage extension '%s' not found", storageID)
	}
	storageExtension, ok := extension.(tailstorageextension.TailStorage)
	if !ok {
		return nil, fmt.Errorf("non-tail-storage extension '%s' found", storageID)
	}
	return storageExtension, nil
}

// reserveSlot blocks until the shard can accept one more batch from
// ConsumeTraces or ctx is done, in which case it returns ctx's error.
func (tsp *tailSamplingSpanProcessor) reserveSlot(ctx context.Context) error {
	if tsp.slots == nil {
		return nil
	}
	select {
	case tsp.slots <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// releaseSlot returns a slot taken by reserveSlot. It never blocks.
func (tsp *tailSamplingSpanProcessor) releaseSlot() {
	select {
	case <-tsp.slots:
	default:
	}
}

// Shutdown is invoked during service shutdown.
func (tsp *tailSamplingSpanProcessor) Shutdown(context.Context) error {
	// All receivers will be shutdown before processors so no sends will be done anymore.
	close(tsp.workChan)
	if tsp.doneChan != nil {
		<-tsp.doneChan
	}
	return nil
}

// dropTrace removes the trace from all memory locations. Returns true if it was removed and false if not found.
func (tsp *tailSamplingSpanProcessor) dropTrace(traceID pcommon.TraceID, deletionTime time.Time) bool {
	trace, ok := tsp.idToTrace[traceID]
	if !ok {
		tsp.logger.Debug("Attempt to delete trace ID not on table", zap.Stringer("id", traceID))
		return false
	}

	delete(tsp.idToTrace, traceID)
	// The trace is gone from idToTrace regardless of whether the storage
	// delete below succeeds, so the counter must be decremented here.
	tsp.tracesOnMemory.Add(-1)
	if err := tsp.tailStorage.Delete(traceID); err != nil {
		tsp.logger.Error("Failed to delete trace from tail storage", zap.Error(err))
		return false
	}
	if trace.deleteElement != nil {
		tsp.deleteTraceQueue.Remove(trace.deleteElement)
	}

	tsp.telemetry.ProcessorTailSamplingSamplingTraceRemovalAge.Record(tsp.ctx, int64(deletionTime.Sub(trace.arrivalTime)/time.Second))
	return true
}

// forwardSpans sends the trace data to the next consumer. it is different from
// releaseSampledTrace in that it does not modify any tsp state.
func (tsp *tailSamplingSpanProcessor) forwardSpans(ctx context.Context, td ptrace.Traces) {
	if err := tsp.nextConsumer.ConsumeTraces(ctx, td); err != nil {
		tsp.logger.Warn(
			"Error sending spans to destination",
			zap.Error(err),
		)
	}
}

// releaseSampledTrace sends the trace data to the next consumer. It
// additionally adds the trace ID to the cache of sampled trace IDs. If the
// trace ID is cached, it deletes the spans from the internal map.
func (tsp *tailSamplingSpanProcessor) releaseSampledTrace(ctx context.Context, id pcommon.TraceID, td *TraceData) {
	for _, hook := range tsp.sampledHooks {
		hook(ctx, id, td)
	}
	tsp.sampledIDCache.Put(id, cache.DecisionMetadata{
		PolicyName: td.PolicyName,
		Threshold:  td.FinalThreshold,
	})
	tsp.forwardSpans(ctx, td.ReceivedBatches)
	_, ok := tsp.sampledIDCache.Get(id)
	if ok {
		tsp.dropTrace(id, time.Now())
	}
}

// releaseNotSampledTrace adds the trace ID to the cache of not sampled trace
// IDs. If the trace ID is cached, it deletes the spans from the internal map.
func (tsp *tailSamplingSpanProcessor) releaseNotSampledTrace(id pcommon.TraceID, td *TraceData) {
	for _, hook := range tsp.nonSampledHooks {
		hook(context.Background(), id, td)
	}
	tsp.nonSampledIDCache.Put(id, cache.DecisionMetadata{PolicyName: td.PolicyName})
	_, ok := tsp.nonSampledIDCache.Get(id)
	if ok {
		tsp.dropTrace(id, time.Now())
	}
}

func getPolicyName(policy *policy) string {
	if policy == nil {
		return ""
	}
	return policy.name
}

func appendToTraces(dest ptrace.Traces, rss ptrace.ResourceSpans) {
	rs := dest.ResourceSpans().AppendEmpty()
	rss.MoveTo(rs)
}

func appendAllTraces(dest, src ptrace.Traces) {
	rs := src.ResourceSpans()
	for i := 0; i < rs.Len(); i++ {
		appendToTraces(dest, rs.At(i))
	}
}
