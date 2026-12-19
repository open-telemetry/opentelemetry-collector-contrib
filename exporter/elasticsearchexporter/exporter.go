// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package elasticsearchexporter // import "github.com/open-telemetry/opentelemetry-collector-contrib/exporter/elasticsearchexporter"

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/Masterminds/semver/v3"
	"github.com/elastic/go-docappender/v2"
	"go.opentelemetry.io/collector/client"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/consumer/consumererror"
	"go.opentelemetry.io/collector/exporter"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/pprofile"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/otel/attribute"
	otelmetric "go.opentelemetry.io/otel/metric"
	"go.uber.org/zap"
	"golang.org/x/sync/errgroup"

	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/elasticsearchexporter/internal/datapoints"
	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/elasticsearchexporter/internal/elasticsearch"
	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/elasticsearchexporter/internal/metadata"
	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/elasticsearchexporter/internal/metricgroup"
	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/elasticsearchexporter/internal/pool"
	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/elasticsearchexporter/internal/serializer/ecsserializer"
	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/elasticsearchexporter/internal/serializer/otelserializer"
)

type elasticsearchExporter struct {
	set                 exporter.Settings
	config              *Config
	index               string
	logstashFormat      LogstashFormatSettings
	defaultMappingMode  MappingMode
	allowedMappingModes map[string]MappingMode
	bulkIndexers        bulkIndexers
	bufferPool          *pool.BufferPool

	documentEncoders         [NumMappingModes]documentEncoder
	documentRouters          [NumMappingModes]documentRouter
	spanEventDocumentRouters [NumMappingModes]documentRouter

	telemetryBuilder *metadata.TelemetryBuilder

	// requestSizes is only used with the
	// exporter.elasticsearch.ExactBatchSizing feature gate.
	requestSizes requestSizeEstimator

	defaultHistogramMapping      datapoints.HistogramMapping
	cumulativeHistogramSupported bool
	exemplarsSupported           bool
	exemplarsEnabled             bool
}

func newExporter(cfg *Config, set exporter.Settings, index string) (*elasticsearchExporter, error) {
	telemetryBuilder, err := metadata.NewTelemetryBuilder(set.TelemetrySettings)
	if err != nil {
		return nil, fmt.Errorf("failed to initialize internal telemetry: %w", err)
	}

	allowedMappingModes := cfg.allowedMappingModes()
	defaultMappingMode := MappingOTel

	if _, ok := allowedMappingModes[MappingOTel.String()]; !ok && len(cfg.Mapping.AllowedModes) > 0 {
		defaultMappingMode = allowedMappingModes[canonicalMappingModeName(cfg.Mapping.AllowedModes[0])]
	}

	exporter := &elasticsearchExporter{
		set:                 set,
		config:              cfg,
		index:               index,
		logstashFormat:      cfg.LogstashFormat,
		allowedMappingModes: allowedMappingModes,
		defaultMappingMode:  defaultMappingMode,
		bufferPool:          pool.NewBufferPool(),
		bulkIndexers:        bulkIndexers{telemetryBuilder: telemetryBuilder},
		telemetryBuilder:    telemetryBuilder,
	}
	for mappingMode := range NumMappingModes {
		encoder, err := newEncoder(mappingMode)
		if err != nil {
			return nil, err
		}
		exporter.documentEncoders[mappingMode] = encoder
		exporter.documentRouters[mappingMode] = newDocumentRouter(mappingMode, index, cfg)
		exporter.spanEventDocumentRouters[mappingMode] = newDocumentRouter(mappingMode, cfg.LogsIndex, cfg)
	}
	return exporter, nil
}

func (e *elasticsearchExporter) Start(ctx context.Context, host component.Host) error {
	if err := e.bulkIndexers.start(ctx, e.config, e.set, host, e.allowedMappingModes); err != nil {
		return fmt.Errorf("error starting bulk indexers: %w", err)
	}
	if e.config.VersionDetection.Enabled {
		esVersion := getElasticsearchVersions(ctx, e.config, e.set, host)
		e.defaultHistogramMapping = resolveDefaultHistogramMapping(e.config, esVersion)
		e.cumulativeHistogramSupported = supportsCumulativeHistograms(esVersion)
		e.exemplarsSupported = supportsExemplars(esVersion)
		e.exemplarsEnabled = metadata.ExporterElasticsearchExemplarsFeatureGate.IsEnabled()

		if e.exemplarsEnabled && !e.exemplarsSupported {
			e.set.Logger.Warn("exemplar feature gate is enabled but Elasticsearch < 9.6.0; exemplars will be dropped")
		}
	}
	return nil
}

func (e *elasticsearchExporter) Shutdown(ctx context.Context) error {
	if err := e.bulkIndexers.shutdown(ctx); err != nil {
		return fmt.Errorf("error shutting down bulk indexers: %w", err)
	}
	if e.telemetryBuilder != nil {
		e.telemetryBuilder.Shutdown()
		e.telemetryBuilder = nil
	}
	return nil
}

func (e *elasticsearchExporter) pushLogsData(ctx context.Context, ld plog.Logs) error {
	mappingModeSessions := mappingModeSessions{indexers: &e.bulkIndexers.modes}
	defer mappingModeSessions.End()

	errs, err := e.encodeLogs(ctx, ld, mappingModeSessions.documentAdder)
	if err != nil {
		return err
	}

	if err := mappingModeSessions.Flush(ctx); err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return cerr
		}
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// encodeLogs encodes the log records into documents, and adds every document
// to the documentAdder that adderFor returns for its mapping mode.
//
// It returns the errors of the log records that could not be encoded or
// added, which do not prevent the other log records from being processed. If
// the error that it returns is not nil, then processing was aborted.
func (e *elasticsearchExporter) encodeLogs(
	ctx context.Context,
	ld plog.Logs,
	adderFor documentAdderFunc,
) (errs []error, err error) {
	defaultMappingMode, err := e.getRequestMappingMode(ctx)
	if err != nil {
		return nil, err
	}

	for _, rl := range ld.ResourceLogs().All() {
		resource := rl.Resource()
		for _, ill := range rl.ScopeLogs().All() {
			scope := ill.Scope()
			mappingMode, err := e.getScopeMappingMode(scope, defaultMappingMode)
			if err != nil {
				return nil, err
			}
			session := adderFor(ctx, mappingMode)
			router := e.documentRouters[int(mappingMode)]
			encoder := e.documentEncoders[int(mappingMode)]

			ec := encodingContext{
				resource:          resource,
				resourceSchemaURL: rl.SchemaUrl(),
				scope:             scope,
				scopeSchemaURL:    ill.SchemaUrl(),
				ecsDoc:            newECSDocument(mappingMode),
			}

			for _, lr := range ill.LogRecords().All() {
				if err := e.pushLogRecord(ctx, router, encoder, ec, lr, session); err != nil {
					if cerr := ctx.Err(); cerr != nil {
						return nil, cerr
					}

					if errors.Is(err, ErrInvalidTypeForBodyMapMode) {
						e.set.Logger.Warn("dropping log record", zap.Error(err))
						continue
					}

					errs = append(errs, err)
				}
			}
		}
	}
	return errs, nil
}

func (e *elasticsearchExporter) pushLogRecord(
	ctx context.Context,
	router documentRouter,
	encoder documentEncoder,
	ec encodingContext,
	record plog.LogRecord,
	bulkIndexerSession documentAdder,
) error {
	ctrl := extractControlAttrs(record.Attributes(), e.config.LogsDynamicID.Enabled, e.config.LogsDynamicPipeline.Enabled)
	if ctrl.noindex {
		return nil
	}
	index, err := router.routeLogRecord(ec.resource, ec.scope, record.Attributes())
	if err != nil {
		return err
	}

	buf := e.bufferPool.NewPooledBuffer()
	docID := ctrl.docID
	pipeline := ctrl.pipeline
	if err := encoder.encodeLog(ec, record, index, buf.Buffer); err != nil {
		buf.Recycle()
		return fmt.Errorf("failed to encode log event: %w", err)
	}

	// not recycling after Add returns an error as we don't know if it's already recycled
	return bulkIndexerSession.Add(ctx, index.Index, docID, pipeline, buf, nil, docappender.ActionCreate)
}

type dataPointsGroup struct {
	resource          pcommon.Resource
	resourceSchemaURL string
	scope             pcommon.InstrumentationScope
	scopeSchemaURL    string
	dataPoints        []datapoints.DataPoint
}

func (p *dataPointsGroup) addDataPoint(dp datapoints.DataPoint) {
	p.dataPoints = append(p.dataPoints, dp)
}

func (e *elasticsearchExporter) pushMetricsData(ctx context.Context, metrics pmetric.Metrics) error {
	defaultMappingMode, err := e.getRequestMappingMode(ctx)
	if err != nil {
		return err
	}
	sessions := mappingModeSessions{indexers: &e.bulkIndexers.modes}
	defer sessions.End()

	type mappingIndexKey struct {
		mappingMode MappingMode
		index       elasticsearch.Index
	}

	// Maintain a 2 layer map to avoid storing lots of copies of index strings
	groupedDataPointsByIndex := make(map[mappingIndexKey]map[metricgroup.HashKey]*dataPointsGroup)

	var validationErrs []error // log instead of returning these so that upstream does not retry
	var errs []error
	for _, resourceMetrics := range metrics.ResourceMetrics().All() {
		resource := resourceMetrics.Resource()
		var hasher metricgroup.DataPointHasher
		var prevScopeMappingMode MappingMode
		for _, scopeMetrics := range resourceMetrics.ScopeMetrics().All() {
			scope := scopeMetrics.Scope()
			mappingMode, err := e.getScopeMappingMode(scope, defaultMappingMode)
			if err != nil {
				return err
			}
			router := e.documentRouters[int(mappingMode)]
			if hasher == nil || mappingMode != prevScopeMappingMode {
				hasher = newDataPointHasher(mappingMode)
				hasher.UpdateResource(resource)
			}
			prevScopeMappingMode = mappingMode

			hasher.UpdateScope(scope)
			for _, metric := range scopeMetrics.Metrics().All() {
				upsertDataPoint := func(dp datapoints.DataPoint) error {
					if dp.HasMappingHint(elasticsearch.HintNoIndex) {
						return nil
					}
					index, err := router.routeDataPoint(resource, scope, dp.Attributes())
					if err != nil {
						return err
					}
					key := mappingIndexKey{
						mappingMode: mappingMode,
						index:       index,
					}
					groupedDataPoints, ok := groupedDataPointsByIndex[key]
					if !ok {
						groupedDataPoints = make(map[metricgroup.HashKey]*dataPointsGroup)
						groupedDataPointsByIndex[key] = groupedDataPoints
					}
					hasher.UpdateDataPoint(dp)
					hashKey := hasher.HashKey()

					if dpGroup, ok := groupedDataPoints[hashKey]; !ok {
						groupedDataPoints[hashKey] = &dataPointsGroup{
							resource:          resource,
							resourceSchemaURL: resourceMetrics.SchemaUrl(),
							scope:             scope,
							scopeSchemaURL:    scopeMetrics.SchemaUrl(),
							dataPoints:        []datapoints.DataPoint{dp},
						}
					} else {
						dpGroup.addDataPoint(dp)
					}
					return nil
				}

				validateNumberDP := func(ndp datapoints.Number) error {
					if err := ndp.Validate(); err != nil {
						e.telemetryBuilder.ElasticsearchDatapointsDropped.Add(ctx, 1,
							otelmetric.WithAttributes(attribute.String("error.type", datapoints.ErrorType(err))))
						return err
					}
					return nil
				}

				switch metric.Type() {
				case pmetric.MetricTypeSum:
					for _, dp := range metric.Sum().DataPoints().All() {
						ndp := datapoints.NewNumber(metric, dp)
						if err := validateNumberDP(ndp); err != nil {
							validationErrs = append(validationErrs, err)
							continue
						}

						if err := upsertDataPoint(ndp); err != nil {
							validationErrs = append(validationErrs, err)
							continue
						}
					}
				case pmetric.MetricTypeGauge:
					for _, dp := range metric.Gauge().DataPoints().All() {
						ndp := datapoints.NewNumber(metric, dp)
						if err := validateNumberDP(ndp); err != nil {
							validationErrs = append(validationErrs, err)
							continue
						}

						if err := upsertDataPoint(ndp); err != nil {
							validationErrs = append(validationErrs, err)
							continue
						}
					}
				case pmetric.MetricTypeExponentialHistogram:
					if metric.ExponentialHistogram().AggregationTemporality() == pmetric.AggregationTemporalityCumulative {
						if !e.cumulativeHistogramSupported {
							validationErrs = append(validationErrs,
								fmt.Errorf("dropping cumulative temporality exponential histogram %q: requires Elasticsearch >= 9.5.0", metric.Name()))
							continue
						}
					}
					hm := e.defaultHistogramMapping
					if mappingMode != MappingOTel {
						hm = datapoints.HistogramMappingTDigest
					}
					for _, dp := range metric.ExponentialHistogram().DataPoints().All() {
						expDp := datapoints.NewExponentialHistogram(metric, dp, hm)
						if err := expDp.Validate(); err != nil {
							validationErrs = append(validationErrs, err)
							continue
						}
						if err := upsertDataPoint(expDp); err != nil {
							validationErrs = append(validationErrs, err)
							continue
						}
					}
				case pmetric.MetricTypeHistogram:
					if metric.Histogram().AggregationTemporality() == pmetric.AggregationTemporalityCumulative {
						if !e.cumulativeHistogramSupported {
							validationErrs = append(validationErrs,
								fmt.Errorf("dropping cumulative temporality histogram %q: requires Elasticsearch >= 9.5.0", metric.Name()))
							continue
						}
					}
					hm := e.defaultHistogramMapping
					if mappingMode != MappingOTel {
						hm = datapoints.HistogramMappingTDigest
					}
					for _, dp := range metric.Histogram().DataPoints().All() {
						hdp := datapoints.NewHistogram(metric, dp, hm)
						if err := hdp.Validate(); err != nil {
							validationErrs = append(validationErrs, err)
							continue
						}
						if err := upsertDataPoint(hdp); err != nil {
							validationErrs = append(validationErrs, err)
							continue
						}
					}
				case pmetric.MetricTypeSummary:
					for _, dp := range metric.Summary().DataPoints().All() {
						if err := upsertDataPoint(datapoints.NewSummary(metric, dp)); err != nil {
							validationErrs = append(validationErrs, err)
							continue
						}
					}
				}
			}
		}
	}

	var exemplarsDroppedGateOff bool
	for key, groupedDataPoints := range groupedDataPointsByIndex {
		for _, dpGroup := range groupedDataPoints {
			buf := e.bufferPool.NewPooledBuffer()
			encoder := e.documentEncoders[int(key.mappingMode)]
			session := sessions.StartSession(ctx, key.mappingMode)

			dynamicTemplates, err := encoder.encodeMetrics(
				encodingContext{
					resource:          dpGroup.resource,
					resourceSchemaURL: dpGroup.resourceSchemaURL,
					scope:             dpGroup.scope,
					scopeSchemaURL:    dpGroup.scopeSchemaURL,
				},
				dpGroup.dataPoints,
				&validationErrs,
				key.index,
				buf.Buffer,
			)
			if err != nil {
				buf.Recycle()
				errs = append(errs, err)
				continue
			}
			if err := session.Add(ctx, key.index.Index, "", "", buf, dynamicTemplates, docappender.ActionCreate); err != nil {
				// not recycling after Add returns an error as we don't know if it's already recycled
				if cerr := ctx.Err(); cerr != nil {
					return cerr
				}
				errs = append(errs, err)
			}

			exemplarsIndex := elasticsearch.NewDataStreamIndex("exemplars", key.index.Dataset, key.index.Namespace)
			for _, dp := range dpGroup.dataPoints {
				if dp.Exemplars().Len() == 0 {
					continue
				}
				// We have exemplars but the feature gate is off and ES supports them.
				if !e.exemplarsEnabled && e.exemplarsSupported {
					exemplarsDroppedGateOff = true
					break
				}
				// We have exemplars but the ES version doesn't support them.
				if !e.exemplarsSupported {
					break
				}
				for _, exemplar := range dp.Exemplars().All() {
					ebuf := e.bufferPool.NewPooledBuffer()
					if err := encoder.encodeExemplar(
						encodingContext{
							resource:          dpGroup.resource,
							resourceSchemaURL: dpGroup.resourceSchemaURL,
							scope:             dpGroup.scope,
							scopeSchemaURL:    dpGroup.scopeSchemaURL,
						},
						dp.Metric(),
						dp.Temporality(),
						exemplar,
						dp.Attributes(),
						exemplarsIndex,
						ebuf.Buffer,
					); err != nil {
						ebuf.Recycle()
						validationErrs = append(validationErrs, err)
						continue
					}
					if err := session.Add(ctx, exemplarsIndex.Index, "", "", ebuf, nil, docappender.ActionCreate); err != nil {
						if cerr := ctx.Err(); cerr != nil {
							return cerr
						}
						errs = append(errs, err)
					}
				}
			}
		}
	}

	if len(validationErrs) > 0 {
		e.set.Logger.Warn("validation errors", zap.Error(errors.Join(validationErrs...)))
	}

	if exemplarsDroppedGateOff {
		e.set.Logger.Debug(
			"dropping exemplars: enable the feature gate to ingest them",
			zap.String("feature_gate", "exporter.elasticsearch.Exemplars"),
		)
	}

	if err := sessions.Flush(ctx); err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return cerr
		}
		errs = append(errs, err)
	}

	return errors.Join(errs...)
}

func (e *elasticsearchExporter) pushTraceData(
	ctx context.Context,
	td ptrace.Traces,
) error {
	sessions := mappingModeSessions{indexers: &e.bulkIndexers.modes}
	defer sessions.End()

	errs, err := e.encodeTraces(ctx, td, sessions.documentAdder)
	if err != nil {
		return err
	}

	if err := sessions.Flush(ctx); err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return cerr
		}
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// encodeTraces encodes the spans and their events into documents, and adds
// every document to the documentAdder that adderFor returns for its mapping
// mode.
//
// It returns the errors of the spans and span events that could not be
// encoded or added, which do not prevent the other ones from being processed.
// If the error that it returns is not nil, then processing was aborted.
func (e *elasticsearchExporter) encodeTraces(
	ctx context.Context,
	td ptrace.Traces,
	adderFor documentAdderFunc,
) (errs []error, err error) {
	defaultMappingMode, err := e.getRequestMappingMode(ctx)
	if err != nil {
		return nil, err
	}

	for _, il := range td.ResourceSpans().All() {
		resource := il.Resource()
		for _, scopeSpan := range il.ScopeSpans().All() {
			scope := scopeSpan.Scope()
			mappingMode, err := e.getScopeMappingMode(scope, defaultMappingMode)
			if err != nil {
				return nil, err
			}
			session := adderFor(ctx, mappingMode)
			router := e.documentRouters[int(mappingMode)]
			spanEventRouter := e.spanEventDocumentRouters[int(mappingMode)]
			encoder := e.documentEncoders[int(mappingMode)]

			ec := encodingContext{
				resource:          resource,
				resourceSchemaURL: il.SchemaUrl(),
				scope:             scope,
				scopeSchemaURL:    scopeSpan.SchemaUrl(),
				ecsDoc:            newECSDocument(mappingMode),
			}

			for _, span := range scopeSpan.Spans().All() {
				if err := e.pushTraceRecord(ctx, router, encoder, ec, span, session); err != nil {
					if cerr := ctx.Err(); cerr != nil {
						return nil, cerr
					}
					errs = append(errs, err)
				}
				for _, spanEvent := range span.Events().All() {
					if err := e.pushSpanEvent(ctx, spanEventRouter, encoder, ec, span, spanEvent, session); err != nil {
						errs = append(errs, err)
					}
				}
			}
		}
	}
	return errs, nil
}

func (e *elasticsearchExporter) pushTraceRecord(
	ctx context.Context,
	router documentRouter,
	encoder documentEncoder,
	ec encodingContext,
	span ptrace.Span,
	bulkIndexerSession documentAdder,
) error {
	ctrl := extractControlAttrs(span.Attributes(), e.config.TracesDynamicID.Enabled, false)
	if ctrl.noindex {
		return nil
	}
	index, err := router.routeSpan(ec.resource, ec.scope, span.Attributes())
	if err != nil {
		return err
	}

	buf := e.bufferPool.NewPooledBuffer()
	docID := ctrl.docID
	if err := encoder.encodeSpan(ec, span, index, buf.Buffer); err != nil {
		buf.Recycle()
		return fmt.Errorf("failed to encode trace record: %w", err)
	}
	// not recycling after Add returns an error as we don't know if it's already recycled
	return bulkIndexerSession.Add(ctx, index.Index, docID, "", buf, nil, docappender.ActionCreate)
}

func (e *elasticsearchExporter) pushSpanEvent(
	ctx context.Context,
	router documentRouter,
	encoder documentEncoder,
	ec encodingContext,
	span ptrace.Span,
	spanEvent ptrace.SpanEvent,
	bulkIndexerSession documentAdder,
) error {
	ctrl := extractControlAttrs(spanEvent.Attributes(), e.config.TracesDynamicID.Enabled, false)
	if ctrl.noindex {
		return nil
	}
	routerIndex, err := router.routeSpanEvent(ec.resource, ec.scope, spanEvent.Attributes())
	if err != nil {
		return err
	}

	buf := e.bufferPool.NewPooledBuffer()
	docID := ctrl.docID
	index, err := encoder.encodeSpanEvent(ec, span, spanEvent, routerIndex, buf.Buffer)
	if err != nil || buf.Buffer.Len() == 0 {
		buf.Recycle()
		return err
	}
	// not recycling after Add returns an error as we don't know if it's already recycled
	return bulkIndexerSession.Add(ctx, index.Index, docID, "", buf, nil, docappender.ActionCreate)
}

// controlAttrs holds the values of control-channel attributes the orchestrator
// needs before encoding a doc: whether to skip indexing entirely (_noindex
// mapping hint), the dynamic document ID, and the dynamic ingest pipeline.
type controlAttrs struct {
	noindex  bool
	docID    string
	pipeline string
}

// extractControlAttrs walks attrs once, collecting every control-channel value
// the push functions would otherwise read via separate pcommon.Map.Get calls.
// captureDocID and capturePipeline mirror the existing config gates
// (Logs/TracesDynamicID.Enabled, LogsDynamicPipeline.Enabled): when false, the
// corresponding value is left empty even if the attribute is present.
func extractControlAttrs(attrs pcommon.Map, captureDocID, capturePipeline bool) controlAttrs {
	var c controlAttrs
	remaining := 1 // MappingHintsAttrKey is always a candidate
	if captureDocID {
		remaining++
	}
	if capturePipeline {
		remaining++
	}
	for k, v := range attrs.All() {
		switch k {
		case elasticsearch.MappingHintsAttrKey:
			remaining--
			if v.Type() != pcommon.ValueTypeSlice {
				break
			}
			for _, h := range v.Slice().All() {
				if h.Str() == string(elasticsearch.HintNoIndex) {
					c.noindex = true
					// If _noindex is specified, nothing else matters.
					return c
				}
			}
		case elasticsearch.DocumentIDAttributeName:
			if captureDocID {
				remaining--
				c.docID = v.AsString()
			}
		case elasticsearch.DocumentPipelineAttributeName:
			if capturePipeline {
				remaining--
				c.pipeline = v.AsString()
			}
		}
		if remaining == 0 {
			break
		}
	}
	return c
}

func (e *elasticsearchExporter) pushProfilesData(ctx context.Context, pd pprofile.Profiles) error {
	// TODO add support for routing profiles to different data_stream.namespaces?
	defaultMappingMode, err := e.getRequestMappingMode(ctx)
	if err != nil {
		return err
	}

	var sessions sessionList
	defer sessions.End()
	startSession := func(indexer bulkIndexer) bulkIndexerSession {
		session := indexer.StartSession(ctx)
		sessions = append(sessions, session)
		return session
	}
	eventsSession := startSession(e.bulkIndexers.profilingEvents)
	stackTracesSession := startSession(e.bulkIndexers.profilingStackTraces)
	stackFramesSession := startSession(e.bulkIndexers.profilingStackFrames)
	executablesSession := startSession(e.bulkIndexers.profilingExecutables)

	// scopeMappingModeSessions is used to create the default session according to
	// the specified mapping mode.
	scopeMappingModeSessions := mappingModeSessions{indexers: &e.bulkIndexers.modes}
	defer scopeMappingModeSessions.End()
	dic := pd.Dictionary()

	var errs []error
	for _, rp := range pd.ResourceProfiles().All() {
		resource := rp.Resource()
		for _, sp := range rp.ScopeProfiles().All() {
			scope := sp.Scope()
			mappingMode, err := e.getScopeMappingMode(scope, defaultMappingMode)
			if err != nil {
				return err
			}
			defaultSession := scopeMappingModeSessions.StartSession(ctx, mappingMode)
			encoder := e.documentEncoders[int(mappingMode)]

			for _, profile := range sp.Profiles().All() {
				ec := encodingContext{
					resource:          resource,
					resourceSchemaURL: rp.SchemaUrl(),
					scope:             scope,
					scopeSchemaURL:    sp.SchemaUrl(),
				}
				if err := e.pushProfileRecord(
					ctx, encoder, ec, dic, profile, defaultSession, eventsSession,
					stackTracesSession, stackFramesSession, executablesSession,
				); err != nil {
					if cerr := ctx.Err(); cerr != nil {
						return cerr
					}

					if errors.Is(err, ErrInvalidTypeForBodyMapMode) {
						e.set.Logger.Warn("dropping profile record", zap.Error(err))
						continue
					}

					errs = append(errs, err)
				}
			}
		}
	}

	if err := sessions.Flush(ctx); err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return cerr
		}
		errs = append(errs, err)
	}
	if err := scopeMappingModeSessions.Flush(ctx); err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return cerr
		}
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

func (*elasticsearchExporter) pushProfileRecord(
	ctx context.Context,
	encoder documentEncoder,
	ec encodingContext,
	dic pprofile.ProfilesDictionary,
	profile pprofile.Profile,
	defaultSession, eventsSession, stackTracesSession, stackFramesSession, executablesSession bulkIndexerSession,
) error {
	return encoder.encodeProfile(ec, dic, profile, func(buf *bytes.Buffer, docID, index string) error {
		switch index {
		case otelserializer.StackTraceIndex, ecsserializer.StackTraceIndex:
			return stackTracesSession.Add(ctx, index, docID, "", buf, nil, docappender.ActionCreate)
		case otelserializer.StackFrameIndex, ecsserializer.StackFrameIndex:
			return stackFramesSession.Add(ctx, index, docID, "", buf, nil, docappender.ActionCreate)
		case otelserializer.AllEventsIndex, ecsserializer.AllEventsIndex:
			return eventsSession.Add(ctx, index, docID, "", buf, nil, docappender.ActionCreate)
		case otelserializer.ExecutablesIndex:
			return executablesSession.Add(ctx, index, docID, "", buf, nil, docappender.ActionCreate)
		case ecsserializer.ExecutablesIndex:
			return executablesSession.Add(ctx, index, docID, "", buf, nil, docappender.ActionUpdate)
		case ecsserializer.ExecutablesSymQueueIndex,
			ecsserializer.LeafFramesSymQueueIndex,
			ecsserializer.HostsMetadataIndex,
			otelserializer.HostsMetadataIndex:
			// These regular indices have a low write-frequency and can share the executablesSession.
			return executablesSession.Add(ctx, index, docID, "", buf, nil, docappender.ActionCreate)
		default:
			// Covers the downsampled events indices (profiling-events-5powNN,
			// profiling-events-5powNN.otel-default).
			return defaultSession.Add(ctx, index, docID, "", buf, nil, docappender.ActionCreate)
		}
	})
}

// documentAdder is the destination of encoded documents.
type documentAdder interface {
	// Add adds an encoded document. The document is consumed by Add, unless
	// an error is returned.
	Add(ctx context.Context, index, docID, pipeline string, document io.WriterTo, dynamicTemplates map[string]string, action string) error
}

// documentAdderFunc returns the destination of the documents that are
// encoded with the given mapping mode.
type documentAdderFunc func(ctx context.Context, mappingMode MappingMode) documentAdder

// mappingModeSessions holds mapping-mode specific bulk indexer sessions.
type mappingModeSessions struct {
	indexers *[NumMappingModes]bulkIndexer
	sessions [NumMappingModes]bulkIndexerSession
	sessionList
}

// StartSession starts a new session for the given mapping mode if one has
// not yet been started, otherwise it returns the existing session.
//
// Note: this is not safe for concurrent use. It is expected to be used
// within a single Consume* call.
func (s *mappingModeSessions) StartSession(ctx context.Context, mappingMode MappingMode) bulkIndexerSession {
	if session := s.sessions[int(mappingMode)]; session != nil {
		return session
	}
	session := s.indexers[int(mappingMode)].StartSession(ctx)
	s.sessions[mappingMode] = session
	s.sessionList = append(s.sessionList, session)
	return session
}

// documentAdder returns the session for the given mapping mode, starting it if
// it has not yet been started. It is a documentAdderFunc.
func (s *mappingModeSessions) documentAdder(ctx context.Context, mappingMode MappingMode) documentAdder {
	return s.StartSession(ctx, mappingMode)
}

// sessionList holds a list of bulkIndexerSession instances.
//
// This provides Flush and End methods that flush/end all sessions in the list.
type sessionList []bulkIndexerSession

// Flush concurrently flushes all sessions.
func (sessions *sessionList) Flush(ctx context.Context) error {
	var g errgroup.Group
	for _, session := range *sessions {
		g.Go(func() error {
			return session.Flush(ctx)
		})
	}
	return g.Wait()
}

// End ends all sessions.
func (sessions *sessionList) End() {
	for _, session := range *sessions {
		session.End()
	}
}

func (e *elasticsearchExporter) getRequestMappingMode(ctx context.Context) (MappingMode, error) {
	const metadataKey = "x-elastic-mapping-mode"

	values := client.FromContext(ctx).Metadata.Get(metadataKey)
	switch n := len(values); n {
	case 0:
		return e.defaultMappingMode, nil
	case 1:
		mode, err := e.parseMappingMode(values[0])
		if err != nil {
			return -1, consumererror.NewPermanent(fmt.Errorf("invalid context mapping mode: %w", err))
		}
		return mode, nil

	default:
		return -1, consumererror.NewPermanent(fmt.Errorf("expected one value for client metadata key %q, got %d", metadataKey, n))
	}
}

func (e *elasticsearchExporter) getScopeMappingMode(
	scope pcommon.InstrumentationScope, defaultMode MappingMode,
) (MappingMode, error) {
	attr, ok := scope.Attributes().Get(elasticsearch.MappingModeAttributeName)
	if !ok {
		return defaultMode, nil
	}
	mode, err := e.parseMappingMode(attr.AsString())
	if err != nil {
		return -1, consumererror.NewPermanent(fmt.Errorf("invalid scope mapping mode: %w", err))
	}
	return mode, nil
}

func (e *elasticsearchExporter) parseMappingMode(s string) (MappingMode, error) {
	mode, ok := e.allowedMappingModes[canonicalMappingModeName(s)]
	if !ok {
		return -1, fmt.Errorf(
			"unsupported mapping mode %q, expected one of %q",
			s, e.config.Mapping.AllowedModes,
		)
	}
	return mode, nil
}

func newDataPointHasher(mode MappingMode) metricgroup.DataPointHasher {
	switch mode {
	case MappingOTel:
		return &metricgroup.OTelDataPointHasher{}
	default:
		// Defaults to ECS for backward compatibility
		return &metricgroup.ECSDataPointHasher{}
	}
}

func resolveDefaultHistogramMapping(cfg *Config, v *semver.Version) datapoints.HistogramMapping {
	if cfg != nil && cfg.VersionDetection.Enabled && supportsExponentialHistograms(v) {
		return datapoints.HistogramMappingExponential
	}
	return datapoints.HistogramMappingTDigest
}
