// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package splunkhecexporter // import "github.com/open-telemetry/opentelemetry-collector-contrib/exporter/splunkhecexporter"

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/goccy/go-json"
	"go.opentelemetry.io/collector/consumer/consumererror"
	"go.opentelemetry.io/collector/exporter/exporterhelper"
	"go.opentelemetry.io/collector/exporter/exporterhelper/xexporterhelper"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/pprofile"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.uber.org/multierr"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/splunk"
	translator "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/translator/splunk"
)

var (
	_ xexporterhelper.Request             = (*hecRequest)(nil)
	_ xexporterhelper.RequestErrorHandler = (*hecRequest)(nil)
)

type hecRequest struct {
	events           [][]byte
	headers          map[string]string
	libraryHeaderSet bool
	permanentErrors  []error
	size             int
}

func newLogsRequestConverter(c *client) xexporterhelper.RequestConverterFunc[plog.Logs] {
	return func(_ context.Context, logs plog.Logs) (xexporterhelper.Request, error) {
		req := &hecRequest{headers: make(map[string]string), events: make([][]byte, 0, logs.LogRecordCount())}
		if token := accessTokenForResources(logs.ResourceLogs().Len(), func(i int) pcommon.Map {
			return logs.ResourceLogs().At(i).Resource().Attributes()
		}); token != "" {
			req.headers["Authorization"] = splunk.BuildHECAuthHeader(token)
		}

		for _, rl := range logs.ResourceLogs().All() {
			for _, sl := range rl.ScopeLogs().All() {
				if !req.libraryHeaderSet {
					req.libraryHeaderSet = true
					if isProfilingData(sl) {
						req.headers[libraryHeaderName] = profilingLibraryName
					}
				}
				for _, record := range sl.LogRecords().All() {
					if c.config.ExportRaw {
						req.events = append(req.events, []byte(record.Body().AsString()+"\n"))
					} else {
						event := translator.LogToSplunkEvent(rl.Resource(), record, c.config.OtelAttrsToHec,
							c.config.HecFields, c.config.Source, c.config.SourceType, c.config.Index)
						appendHECEvent(req, event, c.config.MaxEventSize)
					}
				}
			}
		}
		req.computeBytesSize()
		return req, nil
	}
}

func newTracesRequestConverter(c *client) xexporterhelper.RequestConverterFunc[ptrace.Traces] {
	return func(_ context.Context, traces ptrace.Traces) (xexporterhelper.Request, error) {
		req := &hecRequest{headers: make(map[string]string), events: make([][]byte, 0, traces.SpanCount())}
		if token := accessTokenForResources(traces.ResourceSpans().Len(), func(i int) pcommon.Map {
			return traces.ResourceSpans().At(i).Resource().Attributes()
		}); token != "" {
			req.headers["Authorization"] = splunk.BuildHECAuthHeader(token)
		}
		for _, rs := range traces.ResourceSpans().All() {
			for _, ss := range rs.ScopeSpans().All() {
				for _, span := range ss.Spans().All() {
					appendHECEvent(req, translator.SpanToSplunkEvent(rs.Resource(), span,
						c.config.OtelAttrsToHec, c.config.Source, c.config.SourceType, c.config.Index), c.config.MaxEventSize)
				}
			}
		}
		req.computeBytesSize()
		return req, nil
	}
}

func newMetricsRequestConverter(c *client) xexporterhelper.RequestConverterFunc[pmetric.Metrics] {
	return func(_ context.Context, metrics pmetric.Metrics) (xexporterhelper.Request, error) {
		req := &hecRequest{headers: make(map[string]string), events: make([][]byte, 0, metrics.MetricCount())}
		if token := accessTokenForResources(metrics.ResourceMetrics().Len(), func(i int) pcommon.Map {
			return metrics.ResourceMetrics().At(i).Resource().Attributes()
		}); token != "" {
			req.headers["Authorization"] = splunk.BuildHECAuthHeader(token)
		}

		events := make([]*translator.Event, 0, metrics.MetricCount())
		for _, rm := range metrics.ResourceMetrics().All() {
			for _, sm := range rm.ScopeMetrics().All() {
				for _, metric := range sm.Metrics().All() {
					events = append(events, translator.MetricToSplunkEvent(rm.Resource(), metric, c.logger,
						c.config.OtelAttrsToHec, c.config.Source, c.config.SourceType, c.config.Index)...)
				}
			}
		}
		if c.config.UseMultiMetricFormat {
			merged, err := translator.MergeEventsToMultiMetricFormat(events)
			if err != nil {
				req.permanentErrors = append(req.permanentErrors, consumererror.NewPermanent(fmt.Errorf("error merging events: %w", err)))
				return req, nil
			}
			events = merged
		}
		for _, event := range events {
			appendHECEvent(req, event, c.config.MaxEventSize)
		}
		req.computeBytesSize()
		return req, nil
	}
}

func newProfilesRequestConverter(c *client) xexporterhelper.RequestConverterFunc[pprofile.Profiles] {
	return func(ctx context.Context, profiles pprofile.Profiles) (xexporterhelper.Request, error) {
		logs, permanentErrors, _ := buildProfilesLogsWithProfileRefs(profiles)
		var droppedUnsupported int64
		for _, err := range permanentErrors {
			if _, ok := errors.AsType[*unsupportedProfileError](err); ok {
				droppedUnsupported++
			}
		}
		if c.telemetryBuilder != nil {
			c.telemetryBuilder.ExporterDroppedUnsupportedProfileRecords.Add(ctx, droppedUnsupported)
		}
		converted, err := newLogsRequestConverter(c)(ctx, logs)
		if err != nil {
			return nil, err
		}
		req := converted.(*hecRequest)
		req.permanentErrors = append(req.permanentErrors, permanentErrors...)
		req.computeBytesSize()
		return req, nil
	}
}

func appendHECEvent(req *hecRequest, event *translator.Event, sizeLimit uint) {
	if event == nil {
		return
	}
	buf := jsonBufferPool.Get().(*bytes.Buffer)
	buf.Reset()
	defer jsonBufferPool.Put(buf)

	enc := json.NewEncoder(buf)
	if err := enc.Encode(event); err != nil {
		req.permanentErrors = append(req.permanentErrors, consumererror.NewPermanent(err))
		return
	}
	if uint(buf.Len()) > sizeLimit {
		req.permanentErrors = append(req.permanentErrors, consumererror.NewPermanent(fmt.Errorf("event size %d exceeds limit %d", buf.Len(), sizeLimit)))
		return
	}

	req.events = append(req.events, bytes.Clone(buf.Bytes()))
}

func newHECRequestPusher(c *client) xexporterhelper.RequestConsumeFunc {
	return func(ctx context.Context, req xexporterhelper.Request) error {
		hecReq, ok := req.(*hecRequest)
		if !ok {
			return fmt.Errorf("splunkhecexporter: pusher got %T, expected *hecRequest", req)
		}
		return c.pushHECRequest(ctx, hecReq)
	}
}

func (r *hecRequest) ItemsCount() int { return len(r.events) }

func (r *hecRequest) computeBytesSize() {
	size := 0
	for _, event := range r.events {
		size += len(event)
	}
	r.size = size
}

func (r *hecRequest) BytesSize() int {
	return r.size
}

func (r *hecRequest) OnError(err error) xexporterhelper.Request {
	if reqErr, ok := errors.AsType[*hecRequestError](err); ok {
		newReq := &hecRequest{events: reqErr.events, headers: r.headers, libraryHeaderSet: r.libraryHeaderSet}
		newReq.computeBytesSize()
		return newReq
	}
	return r
}

func (r *hecRequest) MergeSplit(
	_ context.Context,
	maxSize int,
	sizerType exporterhelper.RequestSizerType,
	other xexporterhelper.Request,
) ([]xexporterhelper.Request, error) {
	events := slices.Clone(r.events)
	headers := make(map[string]string, len(r.headers))
	maps.Copy(headers, r.headers)
	libraryHeaderSet := r.libraryHeaderSet
	permanentErrors := slices.Clone(r.permanentErrors)
	if other != nil {
		otherReq, ok := other.(*hecRequest)
		if !ok {
			return nil, fmt.Errorf("splunkhecexporter: incompatible request type %T", other)
		}
		events = append(events, otherReq.events...)
		for name, value := range otherReq.headers {
			if name == libraryHeaderName && libraryHeaderSet {
				continue
			}
			if _, exists := headers[name]; !exists {
				headers[name] = value
			}
		}
		libraryHeaderSet = libraryHeaderSet || otherReq.libraryHeaderSet
		permanentErrors = append(permanentErrors, otherReq.permanentErrors...)
	}

	if maxSize == 0 || sizerType == exporterhelper.RequestSizerTypeRequests || len(events) == 0 {
		return []xexporterhelper.Request{&hecRequest{
			events: events, headers: headers, libraryHeaderSet: libraryHeaderSet, permanentErrors: permanentErrors,
		}}, nil
	}
	if sizerType != exporterhelper.RequestSizerTypeItems && sizerType != exporterhelper.RequestSizerTypeBytes {
		return nil, fmt.Errorf("splunkhecexporter: unsupported request sizer %v", sizerType)
	}

	requests := make([]xexporterhelper.Request, 0, len(events))
	usingBytesSizer := sizerType == exporterhelper.RequestSizerTypeBytes
	for len(events) > 0 {
		end, size := 0, 0
		for end < len(events) {
			nextSize := 1
			if usingBytesSizer {
				nextSize = len(events[end])
			}
			if end > 0 && size+nextSize > maxSize {
				break
			}
			end++
			size += nextSize
			if !usingBytesSizer && end == maxSize {
				break
			}
		}
		if end == 0 { // Keep an individually oversized event as its own request.
			end = 1
		}
		newReq := &hecRequest{events: events[:end], headers: headers, libraryHeaderSet: libraryHeaderSet}
		newReq.computeBytesSize()
		requests = append(requests, newReq)
		events = events[end:]
	}
	requests[0].(*hecRequest).permanentErrors = permanentErrors

	minIndex := 0
	for i := 1; i < len(requests); i++ {
		smaller := requests[i].ItemsCount() < requests[minIndex].ItemsCount()
		if sizerType == exporterhelper.RequestSizerTypeBytes {
			smaller = requests[i].BytesSize() < requests[minIndex].BytesSize()
		}
		if smaller {
			minIndex = i
		}
	}
	requests[minIndex], requests[len(requests)-1] = requests[len(requests)-1], requests[minIndex]
	return requests, nil
}

type hecRequestError struct {
	err    error
	events [][]byte
}

func (e *hecRequestError) Error() string { return e.err.Error() }
func (e *hecRequestError) Unwrap() error { return e.err }

func (c *client) pushHECRequest(ctx context.Context, req *hecRequest) error {
	c.wg.Add(1)
	defer c.wg.Done()

	err := c.pushHECEventsInBatches(ctx, req.events, req.headers)
	if err != nil {
		if permanentErr := multierr.Combine(req.permanentErrors...); permanentErr != nil {
			c.logger.Warn("Telemetry events were dropped during conversion while sending a batch", zap.Error(permanentErr))
		}
		return err
	}
	return multierr.Combine(req.permanentErrors...)
}

func (c *client) pushHECEventsInBatches(ctx context.Context, events [][]byte, headers map[string]string) error {
	buf := c.bufferPool.get()
	defer c.bufferPool.put(buf)
	buf.Reset()
	for _, e := range events {
		_, _ = buf.Write(e)
	}
	if sendErr := c.postEvents(ctx, buf, headers); sendErr != nil {
		return &hecRequestError{err: sendErr, events: events}
	}
	return nil
}
