// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package kafkaexporter // import "github.com/open-telemetry/opentelemetry-collector-contrib/exporter/kafkaexporter"

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"slices"
	"sync"

	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/collector/client"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/config/configopaque"
	"go.opentelemetry.io/collector/consumer/consumererror"
	"go.opentelemetry.io/collector/consumer/consumererror/xconsumererror"
	"go.opentelemetry.io/collector/exporter"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/pprofile"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/collector/pdata/xpdata/xhash"
	"go.opentelemetry.io/collector/pipeline"
	"go.opentelemetry.io/collector/pipeline/xpipeline"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/kafkaexporter/internal/kafkaclient"
	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/kafkaexporter/internal/marshaler"
	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/kafkaexporter/internal/metadata"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/coreinternal/traceutil"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/kafka"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/batchpersignal"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/kafka/topic"
)

type messenger[T any] interface {
	// partitionData returns an iterator that yields key-value pairs
	// where the key is the partition key, and the value is the pdata
	// type (plog.Logs, etc.)
	partitionData(T) iter.Seq2[[]byte, T]

	// partitionAwareRecords marshals data grouped by destination partition,
	// calling yield per record. When unitDone is not nil it is called after
	// each group, once that group's records were yielded, with a function
	// that builds the group's pdata again. It returns false, without yielding, when the data cannot
	// be planned and must take the per-key path.
	partitionAwareRecords(
		ctx context.Context,
		data T,
		partitioner *partitionAwarePartitioner,
		yield func(kgo.Record),
		unitDone func(rebuild func() T),
	) (bool, error)

	// marshalData marshals a pdata type into zero or more messages,
	// invoking yield once per message with its key and value.
	marshalData(data T, yield func(key, value []byte)) error

	// getTopic returns the topic name for the given context and data.
	getTopic(context.Context, T) string

	// getMessageKey returns the Kafka record key derived from client metadata,
	// or nil if message_key_from_metadata_key is not configured or the metadata
	// value is absent.
	getMessageKey(context.Context) []byte

	// newRetryCollector returns add, which copies a unit yielded by
	// partitionData into an accumulator (units may be reused by the
	// iterator, so they must be copied), and wrap, which attaches the
	// accumulated data to err so exporterhelper retries only that data.
	newRetryCollector() (add func(T), wrap func(err error) error)
}

// recordsBuffer is a pooled holder for a batch of kgo.Records. space owns
// the record values; pointers[i] points to space[i] and is what the producer
// API expects. All slices are reused across exports.
type recordsBuffer[T any] struct {
	space    []kgo.Record
	pointers []*kgo.Record
	units    unitTracker[T]
}

// unitTracker records which data produced which records during convertData,
// so a partial produce failure can be retried with only the data behind the
// failed records. Unit i produced records [ends[i-1], ends[i]).
//
// On the partition-aware path srcs[i] builds the pdata of unit i again, so a
// copy of the batch is not held while the produce runs. On the per-key path
// srcs is empty and retryOnly iterates partitionData again.
type unitTracker[T any] struct {
	records int
	ends    []int
	srcs    []func() T
}

func (u *unitTracker[T]) reset() {
	clear(u.srcs)
	u.records, u.ends, u.srcs = 0, u.ends[:0], u.srcs[:0]
}

type kafkaExporter[T any] struct {
	cfg          Config
	set          exporter.Settings
	tb           *metadata.TelemetryBuilder
	logger       *zap.Logger
	newMessenger func(host component.Host) (messenger[T], error)
	messenger    messenger[T]
	producer     *kafkaclient.FranzSyncProducer
	partitioner  *partitionAwarePartitioner
	recordsPool  sync.Pool
}

func newKafkaExporter[T any](
	config Config,
	set exporter.Settings,
	signal pipeline.Signal,
	newMessenger func(component.Host) (messenger[T], error),
) *kafkaExporter[T] {
	exporter := kafkaExporter[T]{
		cfg:          config,
		set:          set,
		logger:       set.Logger,
		newMessenger: newMessenger,
		recordsPool: sync.Pool{
			New: func() any {
				return &recordsBuffer[T]{}
			},
		},
	}
	if config.SignalHeader {
		exporter.cfg.RecordHeaders = append(slices.Clone(config.RecordHeaders), kafkaclient.RecordHeader{
			Name:  kafka.SignalHeaderKey,
			Value: configopaque.String(signal.String()),
		})
	}
	return &exporter
}

func (e *kafkaExporter[T]) Start(ctx context.Context, host component.Host) (err error) {
	tb, err := metadata.NewTelemetryBuilder(e.set.TelemetrySettings)
	if err != nil {
		return err
	}
	e.tb = tb

	if e.messenger, err = e.newMessenger(host); err != nil {
		return err
	}

	partitioner, err := buildPartitioner(e.cfg.RecordPartitioner, host)
	if err != nil {
		return fmt.Errorf("failed to configure record partitioner: %w", err)
	}
	if e.cfg.PartitionAwareBatching.Enabled {
		e.partitioner = newPartitionAwarePartitioner(
			partitioner,
			e.cfg.PartitionAwareBatching.TopicCacheSize,
		)
		partitioner = e.partitioner
	}

	clientCtx, clientCancel := context.WithCancel(context.Background())
	producer, err := kafka.NewFranzSyncProducer(
		ctx,
		host,
		e.cfg.ClientConfig,
		e.cfg.Producer,
		e.cfg.TimeoutSettings.Timeout,
		e.logger,
		kgo.WithContext(clientCtx),
		kgo.WithHooks(kafkaclient.NewFranzProducerMetrics(tb), kafkaclient.NewStatusReporter(host)),
		kgo.RecordPartitioner(partitioner),
	)
	if err != nil {
		clientCancel()
		return err
	}
	e.producer = kafkaclient.NewFranzSyncProducer(producer,
		e.cfg.IncludeMetadataKeys,
		e.cfg.RecordHeaders,
		e.cfg.Producer.MaxMessageBytes,
		clientCancel,
	)
	return nil
}

func (e *kafkaExporter[T]) Close(ctx context.Context) (err error) {
	if e.tb != nil {
		e.tb.Shutdown()
		e.tb = nil
	}
	if e.producer == nil {
		return nil
	}
	err = e.producer.Close(ctx)
	e.producer = nil
	return err
}

func (e *kafkaExporter[T]) exportData(ctx context.Context, data T) error {
	buf := e.recordsPool.Get().(*recordsBuffer[T])
	buf.space = buf.space[:0]
	buf.units.reset()
	defer func() {
		clear(buf.space)
		clear(buf.pointers)
		buf.units.reset()
		e.recordsPool.Put(buf)
	}()
	if err := e.convertData(ctx, data, func(record kgo.Record) {
		buf.space = append(buf.space, record)
	}, &buf.units); err != nil {
		return err
	}
	// Build the pointer slice from space. We do this once here rather
	// than in lockstep with each append, since append may reallocate
	// space's backing array and invalidate earlier pointers.
	buf.pointers = slices.Grow(buf.pointers[:0], len(buf.space))
	for i := range buf.space {
		buf.pointers = append(buf.pointers, &buf.space[i])
	}
	err := e.producer.ExportData(ctx, buf.pointers)
	if err != nil {
		e.logger.Error("kafka records export failed",
			zap.Int("records", len(buf.pointers)),
			zap.Error(err),
		)
		if msgTooLarge, ok := errors.AsType[*kafkaclient.MessageTooLargeError](err); ok {
			e.logger.Error("kafka record exceeds max message size",
				zap.Int("actual_message_bytes", msgTooLarge.RecordBytes),
				zap.Int("max_message_bytes", msgTooLarge.MaxMessageBytes),
			)
		}
		if pe, ok := errors.AsType[*kafkaclient.ProduceError](err); ok {
			if permanentErr := e.permanentWithoutRetries(pe, err); permanentErr != nil {
				return permanentErr
			}
			// Narrow only when exporterhelper will retry.
			if e.cfg.BackOffConfig.Enabled && !consumererror.IsPermanent(err) && len(pe.Failed) < len(buf.pointers) {
				return e.retryOnly(data, &buf.units, pe.Failed, err)
			}
		}
		return err
	}
	// TODO move this logging to a kgo hook, so we capture topic and partition details.
	if e.logger.Core().Enabled(zap.DebugLevel) {
		e.logger.Debug("kafka records exported",
			zap.Int("records", len(buf.pointers)),
		)
	}
	return nil
}

// convertData marshals data into records, calling yield for each. When units
// is not nil, it also records which data produced which records, for
// retryOnly.
func (e *kafkaExporter[T]) convertData(ctx context.Context, data T, yield func(kgo.Record), units *unitTracker[T]) error {
	if e.partitioner != nil {
		recordYield := yield
		var unitDone func(func() T)
		if units != nil {
			recordYield = func(r kgo.Record) {
				units.records++
				yield(r)
			}
			unitDone = func(rebuild func() T) {
				units.ends = append(units.ends, units.records)
				units.srcs = append(units.srcs, rebuild)
			}
		}
		batched, err := e.messenger.partitionAwareRecords(
			ctx,
			data,
			e.partitioner,
			recordYield,
			unitDone,
		)
		if err != nil {
			e.logger.Error("kafka records marshal data failed", zap.Error(err))
			return consumererror.NewPermanent(err)
		}
		if batched {
			return nil
		}
	}

	metadataKey := e.messenger.getMessageKey(ctx)
	for partitionKey, sub := range e.messenger.partitionData(data) {
		topic := e.messenger.getTopic(ctx, sub)
		err := e.messenger.marshalData(sub, func(key, value []byte) {
			// Marshalers may set the key, but a non-nil partition key
			// from partitionData takes precedence. The metadata-derived key
			// is mutually exclusive with partition_* flags (validated at config
			// time), so it applies when partitionData yields nil.
			if partitionKey != nil {
				key = partitionKey
			} else if metadataKey != nil {
				key = metadataKey
			}
			if units != nil {
				units.records++
			}
			yield(kgo.Record{
				Topic: topic,
				Key:   key,
				Value: value,
			})
		})
		if err != nil {
			err = fmt.Errorf("error exporting to topic %q: %w", topic, err)
			e.logger.Error("kafka records marshal data failed",
				zap.String("topic", topic),
				zap.Error(err),
			)
			return consumererror.NewPermanent(err)
		}
		if units != nil {
			units.ends = append(units.ends, units.records)
		}
	}
	return nil
}

// permanentWithoutRetries returns err as permanent when some records failed
// permanently and retry_on_failure is disabled. Nothing would retry the other
// failed records, and a retryable error would make the caller resend records
// the broker already acknowledged, so the batch is reported as permanent, as
// before partial retries. It returns nil otherwise.
func (e *kafkaExporter[T]) permanentWithoutRetries(pe *kafkaclient.ProduceError, err error) error {
	if pe.Permanent == 0 || e.cfg.BackOffConfig.Enabled {
		return nil
	}
	return consumererror.NewPermanent(err)
}

// retryOnly returns err carrying only the data whose records failed, so a
// retry does not resend records the broker already acknowledged. failed holds
// record indices in ascending order.
//
// On the partition-aware path each unit's pdata is built again from its
// group. On the per-key path partitionData is deterministic, so
// iterating it again yields the same units in the same order.
//
// A unit is retried whole. This is exact when a unit marshals to one record,
// which is the case for OTLP encodings. For encodings that write several
// records per unit (jaeger), a unit with both acknowledged and failed records
// is sent again in full.
func (e *kafkaExporter[T]) retryOnly(data T, units *unitTracker[T], failed []int, err error) error {
	add, wrap := e.messenger.newRetryCollector()
	anyFailed := func(start, end int) bool {
		i, _ := slices.BinarySearch(failed, start)
		return i < len(failed) && failed[i] < end
	}
	start := 0
	if len(units.srcs) > 0 { // partition-aware path
		for i, end := range units.ends {
			if anyFailed(start, end) {
				add(units.srcs[i]())
			}
			start = end
		}
	} else {
		unit := 0
		for _, d := range e.messenger.partitionData(data) {
			if unit >= len(units.ends) {
				break
			}
			end := units.ends[unit]
			unit++
			if anyFailed(start, end) {
				add(d)
			}
			start = end
		}
	}
	e.logger.Warn("kafka export partially failed, retrying only failed records",
		zap.Int("records", units.records),
		zap.Int("failed_records", len(failed)),
	)
	return wrap(err)
}

func newTracesExporter(config Config, set exporter.Settings) *kafkaExporter[ptrace.Traces] {
	// Jaeger encodings do their own partitioning, so disable trace ID
	// partitioning when they are configured.
	switch config.Traces.Encoding {
	case "jaeger_proto", "jaeger_json":
		config.PartitionTracesByID = false
	}
	return newKafkaExporter(config, set, pipeline.SignalTraces, func(host component.Host) (messenger[ptrace.Traces], error) {
		marshaler, err := getTracesMarshaler(config.Traces.Encoding, host)
		if err != nil {
			return nil, err
		}
		return &kafkaTracesMessenger{
			config:    config,
			marshaler: marshaler,
		}, nil
	})
}

type kafkaTracesMessenger struct {
	config    Config
	marshaler marshaler.TracesMarshaler
}

func (e *kafkaTracesMessenger) marshalData(td ptrace.Traces, yield func(key, value []byte)) error {
	return e.marshaler.MarshalTraces(td, yield)
}

func (e *kafkaTracesMessenger) getTopic(ctx context.Context, td ptrace.Traces) string {
	return getTopic[ptrace.ResourceSpans](ctx, e.config.Traces, e.config.TopicFromAttribute, td.ResourceSpans().All())
}

func (e *kafkaTracesMessenger) getMessageKey(ctx context.Context) []byte {
	return getMessageKey(ctx, e.config.Traces)
}

func (*kafkaTracesMessenger) newRetryCollector() (func(ptrace.Traces), func(error) error) {
	acc := ptrace.NewTraces()
	return func(td ptrace.Traces) {
			for _, rs := range td.ResourceSpans().All() {
				rs.CopyTo(acc.ResourceSpans().AppendEmpty())
			}
		}, func(err error) error {
			return consumererror.NewTraces(err, acc)
		}
}

func (e *kafkaTracesMessenger) partitionData(td ptrace.Traces) iter.Seq2[[]byte, ptrace.Traces] {
	return func(yield func([]byte, ptrace.Traces) bool) {
		if e.config.PartitionTracesByID {
			for _, td := range batchpersignal.SplitTraces(td) {
				// Note that batchpersignal.SplitTraces guarantees that each trace
				// has exactly one trace, and by implication, at least one span.
				key := []byte(traceutil.TraceIDToHexOrEmptyString(
					td.ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0).TraceID(),
				))
				if !yield(key, td) {
					return
				}
			}
			return
		}
		if e.config.TopicFromAttribute != "" {
			newTraces := ptrace.NewTraces()
			target := newTraces.ResourceSpans().AppendEmpty()
			for _, resourceSpans := range td.ResourceSpans().All() {
				resourceSpans.CopyTo(target)
				// NOTE: The same ptrace.Traces instance (newTraces) is reused and mutated on each iteration.
				// Callers must treat the yielded pdata as ephemeral and must not retain it beyond
				// the current callback/iteration, as its contents will be overwritten on the next yield.
				if !yield(nil, newTraces) {
					return
				}
			}
			return
		}
		yield(nil, td)
	}
}

func newLogsExporter(config Config, set exporter.Settings) *kafkaExporter[plog.Logs] {
	return newKafkaExporter(config, set, pipeline.SignalLogs, func(host component.Host) (messenger[plog.Logs], error) {
		marshaler, err := getLogsMarshaler(config.Logs.Encoding, host)
		if err != nil {
			return nil, err
		}
		return &kafkaLogsMessenger{
			config:    config,
			marshaler: marshaler,
		}, nil
	})
}

type kafkaLogsMessenger struct {
	config    Config
	marshaler marshaler.LogsMarshaler
}

func (e *kafkaLogsMessenger) marshalData(ld plog.Logs, yield func(key, value []byte)) error {
	return e.marshaler.MarshalLogs(ld, yield)
}

func (e *kafkaLogsMessenger) getTopic(ctx context.Context, ld plog.Logs) string {
	return getTopic[plog.ResourceLogs](ctx, e.config.Logs, e.config.TopicFromAttribute, ld.ResourceLogs().All())
}

func (e *kafkaLogsMessenger) getMessageKey(ctx context.Context) []byte {
	return getMessageKey(ctx, e.config.Logs)
}

func (*kafkaLogsMessenger) newRetryCollector() (func(plog.Logs), func(error) error) {
	acc := plog.NewLogs()
	return func(ld plog.Logs) {
			for _, rl := range ld.ResourceLogs().All() {
				rl.CopyTo(acc.ResourceLogs().AppendEmpty())
			}
		}, func(err error) error {
			return consumererror.NewLogs(err, acc)
		}
}

func (e *kafkaLogsMessenger) partitionData(ld plog.Logs) iter.Seq2[[]byte, plog.Logs] {
	return func(yield func([]byte, plog.Logs) bool) {
		splitByResource := e.config.PartitionLogsByResourceAttributes ||
			(e.config.TopicFromAttribute != "" && !e.config.PartitionLogsByTraceID)
		if splitByResource {
			newLogs := plog.NewLogs()
			target := newLogs.ResourceLogs().AppendEmpty()
			for _, resourceLogs := range ld.ResourceLogs().All() {
				var key []byte
				if e.config.PartitionLogsByResourceAttributes {
					hash := xhash.MapHash(resourceLogs.Resource().Attributes())
					key = hash[:]
				}
				resourceLogs.CopyTo(target)
				// NOTE: The same plog.Logs instance (newLogs) is reused and mutated on each iteration.
				// Callers must treat the yielded pdata as ephemeral and must not retain it beyond
				// the current callback/iteration, as its contents will be overwritten on the next yield.
				if !yield(key, newLogs) {
					return
				}
			}
			return
		}
		if e.config.PartitionLogsByTraceID {
			for _, l := range batchpersignal.SplitLogs(ld) {
				var key []byte
				traceID := l.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).TraceID()
				if !traceID.IsEmpty() {
					key = []byte(traceutil.TraceIDToHexOrEmptyString(traceID))
				}
				if !yield(key, l) {
					return
				}
			}
			return
		}
		yield(nil, ld)
	}
}

func newMetricsExporter(config Config, set exporter.Settings) *kafkaExporter[pmetric.Metrics] {
	return newKafkaExporter(config, set, pipeline.SignalMetrics, func(host component.Host) (messenger[pmetric.Metrics], error) {
		marshaler, err := getMetricsMarshaler(config.Metrics.Encoding, host)
		if err != nil {
			return nil, err
		}
		return &kafkaMetricsMessenger{
			config:    config,
			marshaler: marshaler,
		}, nil
	})
}

type kafkaMetricsMessenger struct {
	config    Config
	marshaler marshaler.MetricsMarshaler
}

func (e *kafkaMetricsMessenger) marshalData(md pmetric.Metrics, yield func(key, value []byte)) error {
	return e.marshaler.MarshalMetrics(md, yield)
}

func (e *kafkaMetricsMessenger) getTopic(ctx context.Context, md pmetric.Metrics) string {
	return getTopic[pmetric.ResourceMetrics](ctx, e.config.Metrics, e.config.TopicFromAttribute, md.ResourceMetrics().All())
}

func (e *kafkaMetricsMessenger) getMessageKey(ctx context.Context) []byte {
	return getMessageKey(ctx, e.config.Metrics)
}

func (*kafkaMetricsMessenger) newRetryCollector() (func(pmetric.Metrics), func(error) error) {
	acc := pmetric.NewMetrics()
	return func(md pmetric.Metrics) {
			for _, rm := range md.ResourceMetrics().All() {
				rm.CopyTo(acc.ResourceMetrics().AppendEmpty())
			}
		}, func(err error) error {
			return consumererror.NewMetrics(err, acc)
		}
}

func (e *kafkaMetricsMessenger) partitionData(md pmetric.Metrics) iter.Seq2[[]byte, pmetric.Metrics] {
	return func(yield func([]byte, pmetric.Metrics) bool) {
		splitByResource := e.config.PartitionMetricsByResourceAttributes ||
			e.config.TopicFromAttribute != ""
		if !splitByResource {
			yield(nil, md)
			return
		}
		newMetrics := pmetric.NewMetrics()
		target := newMetrics.ResourceMetrics().AppendEmpty()
		for _, resourceMetrics := range md.ResourceMetrics().All() {
			var key []byte
			if e.config.PartitionMetricsByResourceAttributes {
				hash := xhash.MapHash(resourceMetrics.Resource().Attributes())
				key = hash[:]
			}
			resourceMetrics.CopyTo(target)
			// NOTE: The same pmetric.Metrics instance (newMetrics) is reused and mutated on each iteration.
			// Callers must treat the yielded pdata as ephemeral and must not retain it beyond
			// the current callback/iteration, as its contents will be overwritten on the next yield.
			if !yield(key, newMetrics) {
				return
			}
		}
	}
}

func newProfilesExporter(config Config, set exporter.Settings) *kafkaExporter[pprofile.Profiles] {
	return newKafkaExporter(config, set, xpipeline.SignalProfiles, func(host component.Host) (messenger[pprofile.Profiles], error) {
		marshaler, err := getProfilesMarshaler(config.Profiles.Encoding, host)
		if err != nil {
			return nil, err
		}
		return &kafkaProfilesMessenger{
			config:    config,
			marshaler: marshaler,
		}, nil
	})
}

type kafkaProfilesMessenger struct {
	config    Config
	marshaler marshaler.ProfilesMarshaler
}

func (*kafkaProfilesMessenger) partitionAwareRecords(
	context.Context,
	pprofile.Profiles,
	*partitionAwarePartitioner,
	func(kgo.Record),
	func(func() pprofile.Profiles),
) (bool, error) {
	return false, nil
}

func (e *kafkaProfilesMessenger) marshalData(ld pprofile.Profiles, yield func(key, value []byte)) error {
	return e.marshaler.MarshalProfiles(ld, yield)
}

func (e *kafkaProfilesMessenger) getTopic(ctx context.Context, ld pprofile.Profiles) string {
	return getTopic[pprofile.ResourceProfiles](ctx, e.config.Profiles, e.config.TopicFromAttribute, ld.ResourceProfiles().All())
}

func (e *kafkaProfilesMessenger) getMessageKey(ctx context.Context) []byte {
	return getMessageKey(ctx, e.config.Profiles)
}

func (*kafkaProfilesMessenger) newRetryCollector() (func(pprofile.Profiles), func(error) error) {
	acc := pprofile.NewProfiles()
	var mergeErr error
	return func(pd pprofile.Profiles) {
			// Profiles reference a shared dictionary, so merge rather than
			// copy resources. MergeTo consumes its source, hence the copy.
			unit := pprofile.NewProfiles()
			pd.CopyTo(unit)
			mergeErr = errors.Join(mergeErr, unit.MergeTo(acc))
		}, func(err error) error {
			if mergeErr != nil {
				// Without the subset, retrying everything is the safe choice.
				return err
			}
			return xconsumererror.NewProfiles(err, acc)
		}
}

func (e *kafkaProfilesMessenger) partitionData(pd pprofile.Profiles) iter.Seq2[[]byte, pprofile.Profiles] {
	return func(yield func([]byte, pprofile.Profiles) bool) {
		if e.config.TopicFromAttribute != "" {
			newProfiles := pprofile.NewProfiles()
			// Profiles reference the shared dictionary by index, so every
			// unit needs it. Only ResourceProfiles change between units.
			pd.Dictionary().CopyTo(newProfiles.Dictionary())
			target := newProfiles.ResourceProfiles().AppendEmpty()
			for _, resourceProfiles := range pd.ResourceProfiles().All() {
				resourceProfiles.CopyTo(target)
				// NOTE: The same pprofile.Profiles instance (newProfiles) is reused and mutated on each iteration.
				// Callers must treat the yielded pdata as ephemeral and must not retain it beyond
				// the current callback/iteration, as its contents will be overwritten on the next yield.
				if !yield(nil, newProfiles) {
					return
				}
			}
			return
		}
		yield(nil, pd)
	}
}

type resource interface {
	Resource() pcommon.Resource
}

func getMessageKey(ctx context.Context, signalCfg SignalConfig) []byte {
	if k := signalCfg.MessageKeyFromMetadataKey; k != "" {
		if vals := client.FromContext(ctx).Metadata.Get(k); len(vals) > 0 && vals[0] != "" {
			return []byte(vals[0])
		}
	}
	return nil
}

func getTopic[T resource](ctx context.Context,
	signalCfg SignalConfig,
	topicFromAttribute string,
	resources iter.Seq2[int, T],
) string {
	return resolveTopic(ctx, signalCfg, func() string {
		if topicFromAttribute == "" {
			return ""
		}
		for _, resource := range resources {
			if value, ok := resource.Resource().Attributes().Get(topicFromAttribute); ok && value.Str() != "" {
				return value.Str()
			}
		}
		return ""
	})
}

func resolveTopic(
	ctx context.Context,
	signalCfg SignalConfig,
	attributeTopic func() string,
) string {
	if k := signalCfg.TopicFromMetadataKey; k != "" {
		if topic := client.FromContext(ctx).Metadata.Get(k); len(topic) > 0 {
			return topic[0]
		}
	}
	if topic := attributeTopic(); topic != "" {
		return topic
	}
	if topic, ok := topic.FromContext(ctx); ok {
		return topic
	}
	return signalCfg.Topic
}
