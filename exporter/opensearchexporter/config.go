// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package opensearchexporter // import "github.com/open-telemetry/opentelemetry-collector-contrib/exporter/opensearchexporter"

import (
	"errors"
	"fmt"
	"strings"

	"go.opentelemetry.io/collector/config/confighttp"
	"go.opentelemetry.io/collector/config/configoptional"
	"go.opentelemetry.io/collector/config/configretry"
	"go.opentelemetry.io/collector/exporter/exporterhelper"
)

const (
	// defaultNamespace value is used as ssoTracesExporter.Namespace when component.Config.Namespace is not set.
	defaultNamespace = "namespace"

	// defaultDataset value is used as ssoTracesExporter.Dataset when component.Config.Dataset is not set.
	defaultDataset = "default"

	// defaultBulkAction value is used when component.Config.BulkAction is not set.
	defaultBulkAction = "create"

	// defaultMappingMode value is used when component.Config.MappingSettings.Mode is not set.
	defaultMappingMode = "ss4o"
)

// Config defines configuration for OpenSearch exporter.
type Config struct {
	ClientConfig     confighttp.ClientConfig                                  `mapstructure:"http"`
	BackOffConfig    configretry.BackOffConfig                                `mapstructure:"retry_on_failure"`
	TimeoutSettings  exporterhelper.TimeoutConfig                             `mapstructure:",squash"`
	MappingsSettings MappingsSettings                                         `mapstructure:"mapping"`
	QueueConfig      configoptional.Optional[exporterhelper.QueueBatchConfig] `mapstructure:"sending_queue"`

	// The Observability indices would follow the recommended for immutable data stream ingestion pattern using
	// the data_stream concepts. See https://opensearch.org/docs/latest/dashboards/im-dashboards/datastream/
	// Index pattern will follow the next naming template ss4o_{type}-{dataset}-{namespace}
	Dataset   string `mapstructure:"dataset"`
	Namespace string `mapstructure:"namespace"`

	// LogsIndex configures the index, index alias, or data stream name logs should be indexed in.
	// https://opensearch.org/docs/latest/im-plugin/index/
	// https://opensearch.org/docs/latest/dashboards/im-dashboards/datastream/
	LogsIndex           string `mapstructure:"logs_index"`
	LogsIndexFallback   string `mapstructure:"logs_index_fallback"`
	LogsIndexTimeFormat string `mapstructure:"logs_index_time_format"`

	// TracesIndex configures the index, index alias, or data stream name traces should be indexed in.
	// https://opensearch.org/docs/latest/im-plugin/index/
	// https://opensearch.org/docs/latest/dashboards/im-dashboards/datastream/
	TracesIndex           string `mapstructure:"traces_index"`
	TracesIndexFallback   string `mapstructure:"traces_index_fallback"`
	TracesIndexTimeFormat string `mapstructure:"traces_index_time_format"`

	// MetricsIndex configures the index, index alias, or data stream name metrics should be indexed in.
	// https://opensearch.org/docs/latest/im-plugin/index/
	// https://opensearch.org/docs/latest/dashboards/im-dashboards/datastream/
	MetricsIndex           string `mapstructure:"metrics_index"`
	MetricsIndexFallback   string `mapstructure:"metrics_index_fallback"`
	MetricsIndexTimeFormat string `mapstructure:"metrics_index_time_format"`

	// BulkAction configures the action for ingesting data.
	// Supported values: `create`, `index`, `update`, `upsert`.
	// `update` sends a partial document update ({"doc": <document>}).
	// `upsert` sends an update-or-insert ({"doc": <document>, "doc_as_upsert": true}).
	// Both `update` and `upsert` require `document_id_attribute` to be set.
	// If not specified, the default value `create` will be used.
	BulkAction string `mapstructure:"bulk_action"`

	// DocumentIDAttribute is the name of the attribute whose value is used as the
	// OpenSearch document _id. When set, the exporter reads this attribute from each
	// record and passes it as the document ID in the bulk request. Required when
	// bulk_action is `update` or `upsert`.
	DocumentIDAttribute string `mapstructure:"document_id_attribute"`

	// Pipeline is the optional ID of an ingest pipeline to apply when indexing documents.
	// https://opensearch.org/docs/latest/ingest-pipelines/
	Pipeline string `mapstructure:"pipeline"`
}

var (
	errConfigNoEndpoint               = errors.New("endpoint must be specified")
	errDatasetNoValue                 = errors.New("dataset must be specified")
	errNamespaceNoValue               = errors.New("namespace must be specified")
	errBulkActionInvalid              = errors.New("bulk_action must be one of `create`, `index`, `update`, or `upsert`")
	errUpdateRequiresDocumentID       = errors.New("bulk_action `update` or `upsert` requires document_id_attribute to be set")
	errMappingModeInvalid             = errors.New("mapping.mode is invalid")
	errLogsIndexTimeFormatInvalid     = errors.New("logs_index_time_format contains unsupported or invalid tokens")
	errTracesIndexTimeFormatInvalid   = errors.New("traces_index_time_format contains unsupported or invalid tokens")
	errMetricsIndexTimeFormatInvalid  = errors.New("metrics_index_time_format contains unsupported or invalid tokens")
	errOTelV1DatasetNamespaceUnused   = errors.New(`dataset and namespace are not used by mapping.mode "otel-v1"; remove them or pick a different mode`)
	errMetricsMappingModeUnsupported  = errors.New(`metrics are only supported by mapping.mode "ss4o" and "otel-v1"`)
	errManageIndexTemplateInvalidMode = errors.New("mapping.manage_index_template is only supported with mapping.mode \"otel-v1\"")
	errISMInvalidMode                 = errors.New("mapping.ism.enabled is only supported with mapping.mode \"otel-v1\"")
	errISMDynamicLogsIndex            = errors.New("mapping.ism.enabled is incompatible with dynamic index placeholders (%{...}) in logs_index")
	errISMDynamicTracesIndex          = errors.New("mapping.ism.enabled is incompatible with dynamic index placeholders (%{...}) in traces_index")
	errIndexTemplateFileInvalidMode   = errors.New("mapping.index_template_file requires mapping.manage_index_template to be true with mapping.mode \"otel-v1\"")
)

type MappingsSettings struct {
	// Mode configures the field mappings.
	// Supported modes are the following:
	//
	//   ss4o: exports logs in the Simple Schema for Observability standard.
	//   This mode is enabled by default.
	//   See: https://opensearch.org/docs/latest/observing-your-data/ss4o/
	//
	//   ecs: maps fields defined in the OpenTelemetry Semantic Conventions
	//   to the Elastic Common Schema.
	//   See: https://www.elastic.co/guide/en/ecs/current/index.html
	//
	//   flatten_attributes: uses the ECS mapping but flattens all resource and
	//   log attributes in the record to the top-level.
	//
	//   bodymap: supports only logs and uses the "body" of a log record as the exact content
	//   of the OpenSearch document, without any transformation.
	//   This mapping mode is intended for use cases where the client wishes to have complete control over the
	//   OpenSearch document structure.
	//
	//   otel-v1: exports logs and traces using the OTel v1 schema published by the
	//   OpenSearch Data Prepper project (https://github.com/opensearch-project/data-prepper).
	//   Documents are compatible with OpenSearch Observability dashboards that consume
	//   Data Prepper indices. See the upstream index templates for the canonical field mappings:
	//     https://github.com/opensearch-project/data-prepper/blob/main/data-prepper-plugins/opensearch/src/main/resources/index-template/otel-v1-apm-span-index-standard-template.json
	//     https://github.com/opensearch-project/data-prepper/blob/main/data-prepper-plugins/opensearch/src/main/resources/index-template/logs-otel-v1-index-standard-template.json
	Mode string `mapstructure:"mode"`

	// ManageIndexTemplate controls whether the exporter creates index templates on startup.
	// Only supported when Mode is "otel-v1". Validation will reject this option with other modes.
	ManageIndexTemplate bool `mapstructure:"manage_index_template"`

	// IndexTemplateFile is an optional path to a JSON file whose contents are deep-merged
	// over the built-in otel-v1 index template before it is created. Use it to uplift common
	// attributes to typed fields or to keep high-cardinality attributes un-indexed. Object
	// values are merged recursively; array and scalar values in the file replace the built-in
	// ones. Only used when ManageIndexTemplate is true and Mode is "otel-v1".
	IndexTemplateFile string `mapstructure:"index_template_file"`

	// ISM configures opt-in Index State Management (rollover) policy creation on startup.
	// Only supported when Mode is "otel-v1".
	ISM ISMConfig `mapstructure:"ism"`

	// Additional field mappings.
	Fields map[string]string `mapstructure:"fields"`

	// File to read additional fields mappings from.
	File string `mapstructure:"file"`

	// Field to store timestamp in.  If not set uses the default @timestamp
	TimestampField string `mapstructure:"timestamp_field"`

	// Whether to store timestamp in Epoch milliseconds
	UnixTimestamp bool `mapstructure:"unix_timestamp"`

	// Try to find and remove duplicate fields
	Dedup bool `mapstructure:"dedup"`

	Dedot bool `mapstructure:"dedot"`
}

// ISMConfig configures opt-in Index State Management (ISM) policy creation for otel-v1 indices.
// When enabled, the exporter creates a rollover policy and an initial write-aliased index on
// startup so otel-v1 indices roll over by size/age instead of growing unbounded.
type ISMConfig struct {
	// Enabled controls whether an ISM rollover policy is created on startup.
	Enabled bool `mapstructure:"enabled"`

	// PolicyFile is an optional path to a JSON file containing a full ISM policy body.
	// When set, it is used verbatim instead of the built-in rollover policy, and the
	// RolloverMinSize/RolloverMinIndexAge options are ignored.
	PolicyFile string `mapstructure:"policy_file"`

	// RolloverMinSize is the minimum total index size (across primary shards) before rollover
	// (e.g. "50gb"); maps to the ISM rollover action's min_size. Used only by the built-in
	// policy. Defaults to "50gb" when empty.
	RolloverMinSize string `mapstructure:"rollover_min_size"`

	// RolloverMinIndexAge is the minimum index age before rollover (e.g. "24h").
	// Used only by the built-in policy. Defaults to "24h" when empty.
	RolloverMinIndexAge string `mapstructure:"rollover_min_index_age"`

	// RolloverPriority is the ISM template priority used by the built-in policy to claim the
	// `<alias>-*` index pattern. Increase it if the cluster already has an ISM policy managing
	// the same pattern (OpenSearch rejects overlapping templates that share a priority).
	// Used only by the built-in policy. Defaults to 100 when zero.
	RolloverPriority int `mapstructure:"rollover_priority"`
}

type MappingMode int

// Enum values for MappingMode.
const (
	MappingSS4O MappingMode = iota
	MappingECS
	MappingFlattenAttributes
	MappingBodyMap
	MappingOTelV1
)

func (m MappingMode) String() string {
	switch m {
	case MappingSS4O:
		return "ss4o"
	case MappingECS:
		return "ecs"
	case MappingFlattenAttributes:
		return "flatten_attributes"
	case MappingBodyMap:
		return "bodymap"
	case MappingOTelV1:
		return "otel-v1"
	default:
		return "ss4o"
	}
}

var mappingModes = func() map[string]MappingMode {
	table := map[string]MappingMode{}
	for _, m := range []MappingMode{
		MappingECS,
		MappingSS4O,
		MappingFlattenAttributes,
		MappingBodyMap,
		MappingOTelV1,
	} {
		table[strings.ToLower(m.String())] = m
	}

	return table
}()

// Validate validates the opensearch server configuration.
func (cfg *Config) Validate() error {
	var multiErr []error
	if cfg.ClientConfig.Endpoint == "" {
		multiErr = append(multiErr, errConfigNoEndpoint)
	}

	if cfg.MappingsSettings.Mode == MappingOTelV1.String() {
		// otel-v1 emits Data Prepper-style index names (otel-v1-apm-span,
		// otel-v1-logs); dataset/namespace would be silently dropped, so reject
		// any user-supplied (i.e. non-default) values up front instead of
		// surprising the user. Defaults from newDefaultConfig are tolerated so
		// that switching mode does not require the user to also clear two
		// otherwise-irrelevant fields.
		if (cfg.Dataset != "" && cfg.Dataset != defaultDataset) ||
			(cfg.Namespace != "" && cfg.Namespace != defaultNamespace) {
			multiErr = append(multiErr, errOTelV1DatasetNamespaceUnused)
		}
	} else {
		if cfg.Dataset == "" {
			multiErr = append(multiErr, errDatasetNoValue)
		}
		if cfg.Namespace == "" {
			multiErr = append(multiErr, errNamespaceNoValue)
		}
	}

	// Validate LogsIndexTimeFormat if set
	if cfg.LogsIndexTimeFormat != "" {
		if err := validateTimeFormat(cfg.LogsIndexTimeFormat); err != nil {
			multiErr = append(multiErr, errLogsIndexTimeFormatInvalid)
		}
	}

	// Validate TracesIndexTimeFormat if set
	if cfg.TracesIndexTimeFormat != "" {
		if err := validateTimeFormat(cfg.TracesIndexTimeFormat); err != nil {
			multiErr = append(multiErr, errTracesIndexTimeFormatInvalid)
		}
	}

	// Validate MetricsIndexTimeFormat if set
	if cfg.MetricsIndexTimeFormat != "" {
		if err := validateTimeFormat(cfg.MetricsIndexTimeFormat); err != nil {
			multiErr = append(multiErr, errMetricsIndexTimeFormatInvalid)
		}
	}

	validBulkActions := map[string]bool{"create": true, "index": true, "update": true, "upsert": true}
	if !validBulkActions[cfg.BulkAction] {
		multiErr = append(multiErr, errBulkActionInvalid)
	}

	if (cfg.BulkAction == "update" || cfg.BulkAction == "upsert") && cfg.DocumentIDAttribute == "" {
		multiErr = append(multiErr, errUpdateRequiresDocumentID)
	}

	if _, ok := mappingModes[cfg.MappingsSettings.Mode]; !ok {
		multiErr = append(multiErr, errMappingModeInvalid)
	}

	if cfg.MappingsSettings.ManageIndexTemplate && cfg.MappingsSettings.Mode != MappingOTelV1.String() {
		multiErr = append(multiErr, errManageIndexTemplateInvalidMode)
	}

	// A custom index-template overlay is only meaningful when the exporter is managing the
	// otel-v1 template. Reject it otherwise so the option never silently does nothing.
	if cfg.MappingsSettings.IndexTemplateFile != "" &&
		(!cfg.MappingsSettings.ManageIndexTemplate || cfg.MappingsSettings.Mode != MappingOTelV1.String()) {
		multiErr = append(multiErr, errIndexTemplateFileInvalidMode)
	}

	if cfg.MappingsSettings.ISM.Enabled {
		if cfg.MappingsSettings.Mode != MappingOTelV1.String() {
			multiErr = append(multiErr, errISMInvalidMode)
		}
		// ISM manages a fixed rollover alias for the otel-v1 base index; dynamic per-record
		// index names (%{...}) would bypass the alias, so the two are mutually exclusive.
		if strings.Contains(cfg.LogsIndex, "%{") {
			multiErr = append(multiErr, fmt.Errorf("%w: %q", errISMDynamicLogsIndex, cfg.LogsIndex))
		}
		if strings.Contains(cfg.TracesIndex, "%{") {
			multiErr = append(multiErr, fmt.Errorf("%w: %q", errISMDynamicTracesIndex, cfg.TracesIndex))
		}
	}

	return errors.Join(multiErr...)
}

// validateTimeFormat validates a time format string contains only valid tokens and separators
func validateTimeFormat(format string) error {
	validTokens := []string{"yyyy", "yy", "MM", "dd", "HH", "mm", "ss"}
	remaining := format
	for _, token := range validTokens {
		remaining = strings.ReplaceAll(remaining, token, "")
	}
	// After removing all valid tokens, only allowed separators should remain
	allowed := "-._+"
	for _, r := range remaining {
		if !strings.ContainsRune(allowed, r) {
			return errors.New("invalid time format")
		}
	}
	return nil
}
