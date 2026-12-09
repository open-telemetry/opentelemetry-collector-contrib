// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package kafkaclient // import "github.com/open-telemetry/opentelemetry-collector-contrib/exporter/kafkaexporter/internal/kafkaclient"

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"sync"
	"time"

	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componentstatus"
	"go.opentelemetry.io/collector/config/configopaque"
	"go.opentelemetry.io/collector/consumer/consumererror"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/kafka"
)

var (
	_ kgo.HookBrokerConnect    = (*StatusReporter)(nil)
	_ kgo.HookBrokerDisconnect = (*StatusReporter)(nil)
)

type StatusReporter struct {
	host        component.Host
	connections int
	mu          sync.Mutex
}

func (s *StatusReporter) OnBrokerConnect(_ kgo.BrokerMetadata, _ time.Duration, _ net.Conn, err error) {
	var openConnections int
	s.mu.Lock()
	if err == nil {
		s.connections++
		s.mu.Unlock()
		componentstatus.ReportStatus(s.host, componentstatus.NewEvent(componentstatus.StatusOK))
		return
	}
	openConnections = s.connections
	s.mu.Unlock()

	// only report recoverable errors if none of the brokers are connected
	if openConnections <= 0 {
		componentstatus.ReportStatus(s.host, componentstatus.NewRecoverableErrorEvent(err))
	}
}

func (s *StatusReporter) OnBrokerDisconnect(_ kgo.BrokerMetadata, _ net.Conn) {
	s.mu.Lock()
	if s.connections > 0 {
		s.connections--
	}
	s.mu.Unlock()
}

func NewStatusReporter(host component.Host) *StatusReporter {
	return &StatusReporter{host: host, connections: 0}
}

// MessageTooLargeError wraps a MessageTooLarge Kafka error with the actual
// record size that caused the rejection. The size is computed the same way as
// franz-go's Record.userSize: len(Key) + len(Value) + Σ(len(header.Key) + len(header.Value)).
type MessageTooLargeError struct {
	// RecordBytes is the user-visible size of the record (key + value + headers).
	RecordBytes int
	// MaxMessageBytes is the configured producer max message size.
	MaxMessageBytes int
	Err             error
}

func (e *MessageTooLargeError) Error() string {
	return fmt.Sprintf("record size %d exceeds max %d: %s", e.RecordBytes, e.MaxMessageBytes, e.Err.Error())
}
func (e *MessageTooLargeError) Unwrap() error { return e.Err }

// recordUserSize returns the user-visible size of a kgo.Record, matching
// franz-go's internal userSize calculation.
func recordUserSize(r *kgo.Record) int {
	s := len(r.Key) + len(r.Value)
	for _, h := range r.Headers {
		s += len(h.Key) + len(h.Value)
	}
	return s
}

// RecordHeader includes key-value pairs to be added as headers to Kafka records.
type RecordHeader struct {
	Name  string              `mapstructure:"name"`
	Value configopaque.String `mapstructure:"value"`

	// prevent unkeyed literal initialization
	_ struct{}
}

// FranzSyncProducer is a wrapper around the franz-go client that implements
// the Producer interface. Allowing us to use the franz-go client while
// maintaining compatibility with the existing Kafka exporter code.
type FranzSyncProducer struct {
	client          *kgo.Client
	clientCancel    context.CancelFunc
	metadataKeys    []string
	recordHeaders   []kgo.RecordHeader
	maxMessageBytes int

	propagator       propagation.TextMapPropagator
	propagatorFields []string
}

type plannedPartitionContextKey struct{}

// WithPlannedPartition marks a record context with a partition selected before
// producing. The Kafka exporter partitioner uses this to keep a partition-aware
// batch on the partition for which it was built.
func WithPlannedPartition(ctx context.Context, partition int) context.Context {
	return context.WithValue(ctx, plannedPartitionContextKey{}, partition)
}

// PlannedPartition returns a partition selected before producing.
func PlannedPartition(ctx context.Context) (int, bool) {
	if ctx == nil {
		return 0, false
	}
	partition, ok := ctx.Value(plannedPartitionContextKey{}).(int)
	return partition, ok
}

// NewFranzSyncProducer Franz-go producer from a kgo.Client and a Messenger.
// clientCancel must cancel the context passed to kgo.WithContext when the client was created;
// it is called by Close to unblock any in-flight ProduceSync calls.
func NewFranzSyncProducer(client *kgo.Client,
	metadataKeys []string,
	recordHeaders []RecordHeader,
	maxMessageBytes int,
	clientCancel context.CancelFunc,
) *FranzSyncProducer {
	propagator := otel.GetTextMapPropagator()
	propagatorFields := propagator.Fields()
	if len(propagatorFields) == 0 {
		propagator = nil
	}
	headers := make([]kgo.RecordHeader, 0, len(recordHeaders))
	for _, pair := range recordHeaders {
		headers = append(headers, kgo.RecordHeader{
			Key:   pair.Name,
			Value: []byte(pair.Value),
		})
	}

	return &FranzSyncProducer{
		client:           client,
		clientCancel:     clientCancel,
		metadataKeys:     metadataKeys,
		recordHeaders:    headers,
		maxMessageBytes:  maxMessageBytes,
		propagator:       propagator,
		propagatorFields: propagatorFields,
	}
}

// ExportData sends a batch of records to Kafka. It attaches configured
// record headers, per-call metadata-derived headers, and trace context headers
// to each record before producing. When injecting trace context, it replaces
// configured and metadata-derived headers for all propagator fields.
func (p *FranzSyncProducer) ExportData(ctx context.Context, records []*kgo.Record) error {
	metadataHeaders := metadataToHeaders(ctx, p.metadataKeys)
	var traceHeaders kafka.HeaderCarrier
	var excludedKeys []string
	if p.propagator != nil && trace.SpanContextFromContext(ctx).IsValid() {
		p.propagator.Inject(ctx, &traceHeaders)
		excludedKeys = p.propagatorFields
	}
	var headers []kgo.RecordHeader
	if n := len(p.recordHeaders) + len(metadataHeaders) + len(traceHeaders); n > 0 {
		headers = make([]kgo.RecordHeader, 0, n)
		headers = appendHeadersExcept(headers, p.recordHeaders, excludedKeys)
		headers = appendHeadersExcept(headers, metadataHeaders, excludedKeys)
		headers = append(headers, traceHeaders...)
	}
	for _, r := range records {
		r.Headers = headers
		if partition, ok := PlannedPartition(r.Context); ok {
			// Request conversion may happen before queueing. Rebase the marker
			// onto the current export context so hooks observe this attempt's
			// context rather than the converter's potentially expired context.
			r.Context = WithPlannedPartition(ctx, partition)
		} else {
			// franz-go sets Record.Context to the produce ctx when it is nil
			// and fails the record once that ctx is done. A retried record
			// would keep the previous attempt's expired ctx and fail on every
			// retry.
			r.Context = nil
		}
	}
	result := p.client.ProduceSync(ctx, records...)
	if result.FirstErr() == nil {
		return nil
	}
	return newProduceError(records, result, p.maxMessageBytes)
}

// ProduceError reports the final outcome of an ExportData call in which at
// least one record failed. Records not listed in Failed were acknowledged by
// the broker and must not be sent again, as that would duplicate them.
//
// ExportData wraps a ProduceError in consumererror.NewPermanent only when
// every failure is permanent. A mix of permanent and retryable failures is
// retryable as a whole: callers retry the Failed records, and once only
// permanent failures remain the error becomes permanent, so the loss is
// reported rather than hidden behind a successful retry.
type ProduceError struct {
	// Failed holds the indices, in ascending order, of the records passed to
	// ExportData that failed.
	Failed []int
	// Permanent is the number of failed records whose failure is permanent.
	Permanent int
	err       error
}

func (e *ProduceError) Error() string { return e.err.Error() }
func (e *ProduceError) Unwrap() error { return e.err }

// newProduceError classifies every failed result. ProduceSync returns results
// in completion order, so they are mapped back to input indices by pointer.
func newProduceError(records []*kgo.Record, result kgo.ProduceResults, maxMessageBytes int) error {
	index := make(map[*kgo.Record]int, len(records))
	for i, r := range records {
		index[r] = i
	}
	var (
		errs      []error
		failed    []int
		permanent int
	)
	for _, r := range result {
		if r.Err == nil {
			continue
		}
		var err error
		if errors.Is(r.Err, kerr.MessageTooLarge) {
			err = fmt.Errorf("error exporting to topic %q: %w", r.Record.Topic,
				&MessageTooLargeError{RecordBytes: recordUserSize(r.Record), MaxMessageBytes: maxMessageBytes, Err: r.Err})
		} else {
			err = fmt.Errorf("error exporting to topic %q: %w", r.Record.Topic, r.Err)
		}
		errs = append(errs, err)
		// Errors franz-go defines as non-retriable are permanent. Anything
		// else (retriable broker errors, record timeouts, context errors)
		// may succeed on a later attempt.
		if kgoErr, ok := errors.AsType[*kerr.Error](r.Err); ok && !kgoErr.Retriable {
			permanent++
		}
		if i, ok := index[r.Record]; ok {
			failed = append(failed, i)
		}
	}
	slices.Sort(failed)
	err := &ProduceError{Failed: failed, Permanent: permanent, err: errors.Join(errs...)}
	if permanent == len(errs) {
		return consumererror.NewPermanent(err)
	}
	return err
}

// Close shuts down the producer, unblocking any in-flight ExportData call.
func (p *FranzSyncProducer) Close(ctx context.Context) error {
	if p.clientCancel != nil {
		p.clientCancel()
	}
	done := make(chan struct{})
	go func() {
		p.client.Close()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
