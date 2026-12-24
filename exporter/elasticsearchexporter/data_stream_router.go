// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package elasticsearchexporter // import "github.com/open-telemetry/opentelemetry-collector-contrib/exporter/elasticsearchexporter"

import (
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"

	"go.opentelemetry.io/collector/pdata/pcommon"

	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/elasticsearchexporter/internal/elasticsearch"
)

var componentsRegex = []*regexp.Regexp{
	regexp.MustCompile(`/receiver/(\w+receiver)`),
	regexp.MustCompile(`/connector/(\w+connector)`),
}

var selfTelemetryScopeNames = map[string]bool{
	"go.opentelemetry.io/collector/receiver/receiverhelper":   true,
	"go.opentelemetry.io/collector/scraper/scraperhelper":     true,
	"go.opentelemetry.io/collector/processor/processorhelper": true,
	"go.opentelemetry.io/collector/exporter/exporterhelper":   true,
	"go.opentelemetry.io/collector/service":                   true,
}

const (
	maxDataStreamBytes          = 100
	maxIndexBytes               = 255
	disallowedNamespaceRunes    = "\\/*?\"<>| ,#:"
	disallowedDatasetRunes      = "-\\/*?\"<>| ,#:"
	disallowedIndexRunes        = "\\/*?\"<>| ,#:"
	encodingFormatAttributeName = "encoding.format"
)

// isAllowedDataStreamType reports whether dsType is a valid data_stream.type
// value that users may set via attributes when using the 'bodymap' mapping mode.
func isAllowedDataStreamType(dsType string) bool {
	switch dsType {
	case defaultDataStreamTypeLogs,
		defaultDataStreamTypeMetrics,
		defaultDataStreamTypeTraces,
		defaultDataStreamTypeProfiles,
		defaultDataStreamTypeSynthetics,
		defaultDataStreamTypeExemplars:
		return true
	default:
		return false
	}
}

// disallowedSet is a set of disallowed ASCII runes together with a byte lookup
// table of everything that forces the general strings.Map path: uppercase
// ASCII, disallowed runes, and every non-ASCII byte.
type disallowedSet struct {
	runes         string
	needsSanitize [256]bool
}

func newDisallowedSet(runes string) *disallowedSet {
	d := &disallowedSet{runes: runes}
	for i := 0x80; i < len(d.needsSanitize); i++ {
		d.needsSanitize[i] = true
	}
	for c := 'A'; c <= 'Z'; c++ {
		d.needsSanitize[c] = true
	}
	for _, c := range runes {
		d.needsSanitize[c] = true
	}
	return d
}

var (
	datasetDisallowed   = newDisallowedSet(disallowedDatasetRunes)
	namespaceDisallowed = newDisallowedSet(disallowedNamespaceRunes)
)

// needsSanitizing reports whether s contains a byte that sanitizing would change
// or that is not ASCII (such strings take the general strings.Map path).
func (d *disallowedSet) needsSanitizing(s string) bool {
	for i := 0; i < len(s); i++ {
		if d.needsSanitize[s[i]] {
			return true
		}
	}
	return false
}

func truncateField(field string, limit int) string {
	if len(field) > limit {
		return field[:limit]
	}
	return field
}

// Sanitize the datastream fields (dataset, namespace) to apply restrictions
// as outlined in https://www.elastic.co/guide/en/ecs/current/ecs-data_stream.html
// The suffix will be appended after truncation of max bytes.
func sanitizeDataStreamField(field string, disallowed *disallowedSet, appendSuffix string) string {
	return sanitizeDataStreamFieldBase(field, disallowed, len(appendSuffix)) + appendSuffix
}

// sanitizeDataStreamFieldBase is sanitizeDataStreamField without appending the
// suffix; suffixLen is only used to compute the truncation limit. Fields that
// are already lowercase ASCII without disallowed runes are returned as is,
// without allocating.
func sanitizeDataStreamFieldBase(field string, disallowed *disallowedSet, suffixLen int) string {
	if disallowed.needsSanitizing(field) {
		field = strings.Map(func(r rune) rune {
			if strings.ContainsRune(disallowed.runes, r) {
				return '_'
			}
			return unicode.ToLower(r)
		}, field)
	}
	return truncateField(field, maxDataStreamBytes-suffixLen)
}

// Sanitize the index name to apply restrictions
// as outlined in Elasticsearch index naming rules.
// https://www.elastic.co/docs/api/doc/elasticsearch/operation/operation-indices-create#operation-indices-create-index
func sanitizeIndexName(index string) string {
	index = strings.Map(func(r rune) rune {
		if strings.ContainsRune(disallowedIndexRunes, r) {
			return '_'
		}
		return unicode.ToLower(r)
	}, index)

	if len(index) > maxIndexBytes {
		index = index[:maxIndexBytes]
	}

	index = strings.TrimLeft(index, "-_+")

	if index == "." || index == ".." {
		return ""
	}

	return index
}

// documentRouter is an interface for routing records to the appropriate
// index or data stream. The router may mutate record attributes.
type documentRouter interface {
	routeLogRecord(resource pcommon.Resource, scope pcommon.InstrumentationScope, recordAttrs pcommon.Map) (elasticsearch.Index, error)
	routeDataPoint(resource pcommon.Resource, scope pcommon.InstrumentationScope, recordAttrs pcommon.Map) (elasticsearch.Index, error)
	routeSpan(resource pcommon.Resource, scope pcommon.InstrumentationScope, recordAttrs pcommon.Map) (elasticsearch.Index, error)
	routeSpanEvent(resource pcommon.Resource, scope pcommon.InstrumentationScope, recordAttrs pcommon.Map) (elasticsearch.Index, error)
}

// newDocumentRouter returns a router that routes document based on configured mode, static index config, and config.
func newDocumentRouter(mode MappingMode, staticIndex string, cfg *Config) documentRouter {
	var router documentRouter
	if staticIndex == "" {
		router = dynamicDocumentRouter{
			mode: mode,
		}
	} else {
		router = staticDocumentRouter{
			index: elasticsearch.Index{Index: staticIndex},
		}
	}
	if cfg.LogstashFormat.Enabled {
		router = logstashDocumentRouter{inner: router, logstashFormat: cfg.LogstashFormat}
	}
	return router
}

type staticDocumentRouter struct {
	index elasticsearch.Index
}

func (r staticDocumentRouter) routeLogRecord(resource pcommon.Resource, scope pcommon.InstrumentationScope, recordAttrs pcommon.Map) (elasticsearch.Index, error) {
	return r.route(resource, scope, recordAttrs)
}

func (r staticDocumentRouter) routeDataPoint(resource pcommon.Resource, scope pcommon.InstrumentationScope, recordAttrs pcommon.Map) (elasticsearch.Index, error) {
	return r.route(resource, scope, recordAttrs)
}

func (r staticDocumentRouter) routeSpan(resource pcommon.Resource, scope pcommon.InstrumentationScope, recordAttrs pcommon.Map) (elasticsearch.Index, error) {
	return r.route(resource, scope, recordAttrs)
}

func (r staticDocumentRouter) routeSpanEvent(resource pcommon.Resource, scope pcommon.InstrumentationScope, recordAttrs pcommon.Map) (elasticsearch.Index, error) {
	return r.route(resource, scope, recordAttrs)
}

func (r staticDocumentRouter) route(_ pcommon.Resource, _ pcommon.InstrumentationScope, _ pcommon.Map) (elasticsearch.Index, error) {
	return r.index, nil
}

type dynamicDocumentRouter struct {
	mode MappingMode
}

func (r dynamicDocumentRouter) routeLogRecord(resource pcommon.Resource, scope pcommon.InstrumentationScope, recordAttrs pcommon.Map) (elasticsearch.Index, error) {
	return routeRecord(resource, scope, recordAttrs, r.mode, defaultDataStreamTypeLogs)
}

func (r dynamicDocumentRouter) routeDataPoint(resource pcommon.Resource, scope pcommon.InstrumentationScope, recordAttrs pcommon.Map) (elasticsearch.Index, error) {
	return routeRecord(resource, scope, recordAttrs, r.mode, defaultDataStreamTypeMetrics)
}

func (r dynamicDocumentRouter) routeSpan(resource pcommon.Resource, scope pcommon.InstrumentationScope, recordAttrs pcommon.Map) (elasticsearch.Index, error) {
	return routeRecord(resource, scope, recordAttrs, r.mode, defaultDataStreamTypeTraces)
}

func (r dynamicDocumentRouter) routeSpanEvent(resource pcommon.Resource, scope pcommon.InstrumentationScope, recordAttrs pcommon.Map) (elasticsearch.Index, error) {
	return routeRecord(resource, scope, recordAttrs, r.mode, defaultDataStreamTypeLogs)
}

type logstashDocumentRouter struct {
	inner          documentRouter
	logstashFormat LogstashFormatSettings
}

func (r logstashDocumentRouter) routeLogRecord(resource pcommon.Resource, scope pcommon.InstrumentationScope, recordAttrs pcommon.Map) (elasticsearch.Index, error) {
	return r.route(r.inner.routeLogRecord(resource, scope, recordAttrs))
}

func (r logstashDocumentRouter) routeDataPoint(resource pcommon.Resource, scope pcommon.InstrumentationScope, recordAttrs pcommon.Map) (elasticsearch.Index, error) {
	return r.route(r.inner.routeDataPoint(resource, scope, recordAttrs))
}

func (r logstashDocumentRouter) routeSpan(resource pcommon.Resource, scope pcommon.InstrumentationScope, recordAttrs pcommon.Map) (elasticsearch.Index, error) {
	return r.route(r.inner.routeSpan(resource, scope, recordAttrs))
}

func (r logstashDocumentRouter) routeSpanEvent(resource pcommon.Resource, scope pcommon.InstrumentationScope, recordAttrs pcommon.Map) (elasticsearch.Index, error) {
	return r.route(r.inner.routeSpanEvent(resource, scope, recordAttrs))
}

func (r logstashDocumentRouter) route(index elasticsearch.Index, err error) (elasticsearch.Index, error) {
	if err != nil {
		return elasticsearch.Index{}, err
	}
	formattedIndex, err := generateIndexWithLogstashFormat(index.Index, &r.logstashFormat, time.Now())
	if err != nil {
		return elasticsearch.Index{}, err
	}
	return elasticsearch.Index{Index: formattedIndex}, nil
}

func routeRecord(
	resource pcommon.Resource,
	scope pcommon.InstrumentationScope,
	recordAttr pcommon.Map,
	mode MappingMode,
	defaultDSType string,
) (elasticsearch.Index, error) {
	resourceAttr := resource.Attributes()
	scopeAttr := scope.Attributes()

	// Order:
	// 1. elasticsearch.index from attributes
	// 2. read data_stream.* from attributes
	// 3. scope-based routing
	// 4. use default hardcoded data_stream.*
	if esIndex, esIndexExists := getFromAttributes(elasticsearch.IndexAttributeName, "", recordAttr, scopeAttr, resourceAttr); esIndexExists {
		// Advanced users can route documents by setting IndexAttributeName in a processor earlier in the pipeline.
		// If `data_stream.*` needs to be set in the document, users should use `data_stream.*` attributes.
		sanitized := sanitizeIndexName(esIndex)
		if sanitized == "" {
			return elasticsearch.Index{}, fmt.Errorf("invalid index name: %q", esIndex)
		}
		return elasticsearch.Index{Index: sanitized}, nil
	}

	dataset, datasetExists := getFromAttributes(elasticsearch.DataStreamDataset, defaultDataStreamDataset, recordAttr, scopeAttr, resourceAttr)
	namespace, _ := getFromAttributes(elasticsearch.DataStreamNamespace, defaultDataStreamNamespace, recordAttr, scopeAttr, resourceAttr)

	dsType := defaultDSType
	// if mapping mode is bodymap, allow overriding data_stream.type
	if mode == MappingBodyMap {
		dsType, _ = getFromAttributes(elasticsearch.DataStreamType, defaultDSType, recordAttr, scopeAttr, resourceAttr)
		if !isAllowedDataStreamType(dsType) {
			return elasticsearch.Index{}, fmt.Errorf("data_stream.type %q is not allowed for 'bodymap' mapping mode", dsType)
		}
	}

	// Only use scope-based routing if dataset is not specified.
	if !datasetExists {
		if ds, ok := applyScopeRouting(scope); ok {
			dataset = ds
		}
	}

	// For dataset, the naming convention for datastream is expected to be "logs-[dataset].otel-[namespace]".
	// This is in order to match the built-in logs-*.otel-* index template.
	var datasetSuffix string
	if mode == MappingOTel {
		datasetSuffix += ".otel"
	}

	dataset = sanitizeDataStreamFieldBase(dataset, datasetDisallowed, len(datasetSuffix))
	namespace = sanitizeDataStreamFieldBase(namespace, namespaceDisallowed, 0)
	return elasticsearch.NewDataStreamIndexWithSuffix(dsType, dataset, datasetSuffix, namespace), nil
}

func applyScopeRouting(scope pcommon.InstrumentationScope) (string, bool) {
	// Priority:
	// 1. self-telemetry
	// 2. encoding-based routing
	// 3. receiver-based routing

	// For collector self-telemetry, use a fixed dataset name
	if selfTelemetryScopeNames[scope.Name()] {
		return collectorSelfTelemetryDataStreamDataset, true
	}

	// Encoding-based routing
	// Encoding extensions may set the `encoding.format` scope attribute according to log types.
	// For example, awslogsencodingextension sets `aws.elbaccess`, `aws.vpcflow`, etc.
	if format, ok := scope.Attributes().Get(encodingFormatAttributeName); ok {
		if format.Type() == pcommon.ValueTypeStr {
			if stringVal := format.Str(); stringVal != "" {
				return stringVal, true
			}
		}
	}

	// {receiver/connector}-based routing
	// For example, hostmetricsreceiver (or hostmetricsreceiver.otel in the OTel output mode)
	// for the scope name
	// github.com/open-telemetry/opentelemetry-collector-contrib/receiver/hostmetricsreceiver/internal/scraper/cpuscraper
	for _, componentRegex := range componentsRegex {
		loc := componentRegex.FindStringSubmatchIndex(scope.Name())
		if len(loc) == 4 {
			return scope.Name()[loc[2]:loc[3]], true
		}
	}

	return "", false
}
