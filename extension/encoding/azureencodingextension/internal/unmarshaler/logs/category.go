// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package logs // import "github.com/open-telemetry/opentelemetry-collector-contrib/extension/encoding/azureencodingextension/internal/unmarshaler/logs"

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	jsoniter "github.com/json-iterator/go"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	conventions "go.opentelemetry.io/otel/semconv/v1.45.0"

	"github.com/open-telemetry/opentelemetry-collector-contrib/extension/encoding/azureencodingextension/internal/unmarshaler"
)

// List of supported Azure Resource Log Categories
const (
	categoryApplicationGatewayAccessLog        = "ApplicationGatewayAccessLog"
	categoryApplicationGatewayPerformanceLog   = "ApplicationGatewayPerformanceLog"
	categoryApplicationGatewayFirewallLog      = "ApplicationGatewayFirewallLog"
	categoryAppServiceAppLogs                  = "AppServiceAppLogs"
	categoryAppServiceAuditLogs                = "AppServiceAuditLogs"
	categoryAppServiceAuthenticationLogs       = "AppServiceAuthenticationLogs"
	categoryAppServiceConsoleLogs              = "AppServiceConsoleLogs"
	categoryAppServiceFileAuditLogs            = "AppServiceFileAuditLogs"
	categoryAppServiceHTTPLogs                 = "AppServiceHTTPLogs"
	categoryAppServiceIPSecAuditLogs           = "AppServiceIPSecAuditLogs"
	categoryAppServicePlatformLogs             = "AppServicePlatformLogs"
	categoryAzureCdnAccessLog                  = "AzureCdnAccessLog"
	categoryAzureMSApplicationMetricsLog       = "ApplicationMetricsLogs"
	categoryAzureMSDiagnosticErrorLog          = "DiagnosticErrorLogs"
	categoryAzureMSOperationalLog              = "OperationalLogs"
	categoryAzureMSRuntimeAuditLog             = "RuntimeAuditLogs"
	categoryAzureMSVNetAndIPFilteringLog       = "VNetAndIPFilteringLogs"
	categoryDataFactoryActivityRuns            = "ActivityRuns"
	categoryDataFactoryPipelineRuns            = "PipelineRuns"
	categoryDataFactoryTriggerRuns             = "TriggerRuns"
	categoryFrontDoorAccessLog                 = "FrontDoorAccessLog"
	categoryFrontDoorHealthProbeLog            = "FrontDoorHealthProbeLog"
	categoryFrontdoorWebApplicationFirewallLog = "FrontDoorWebApplicationFirewallLog"
	categoryFunctionAppLogs                    = "FunctionAppLogs"
	categoryStorageRead                        = "StorageRead"
	categoryStorageWrite                       = "StorageWrite"
	categoryStorageDelete                      = "StorageDelete"
	categoryAdministrative                     = "Administrative"
	categoryAlert                              = "Alert"
	categoryAutoscale                          = "Autoscale"
	categorySecurity                           = "Security"
	categoryPolicy                             = "Policy"
	categoryRecommendation                     = "Recommendation"
	categoryResourceHealth                     = "ResourceHealth"
	categoryServiceHealth                      = "ServiceHealth"
)

// Non-SemConv attributes that are used for common Azure Log Record fields
const (
	// OpenTelemetry attribute name for Azure Correlation ID,
	// from `correlationId` field in Azure Log Record
	attributeAzureCorrelationID = "azure.correlation_id"

	// OpenTelemetry attribute name for Azure Operation Version,
	// from `operationVersion` field in Azure Log Record
	attributeAzureOperationVersion = "azure.operation.version"

	// OpenTelemetry attribute name for generic Azure Operation Duration,
	// from `durationMs` field in Azure Log Record
	attributeAzureOperationDuration = "azure.operation.duration"

	// OpenTelemetry attribute name for Azure Log Record properties,
	// from `properties` field in Azure Log Record
	// Used when we cannot map parse "properties" field or
	// cannot map parsed "properties" to attributes directly
	attributesAzureProperties = "azure.properties"

	// OpenTelemetry attribute name for Azure Result Type,
	// from `resultType` field in Azure Log Record
	attributeAzureResultType = "azure.result.type"

	// OpenTelemetry attribute name for Azure Result Signature,
	// from `resultSignature` field in Azure Log Record
	attributeAzureResultSignature = "azure.result.signature"

	// OpenTelemetry attribute name for Azure Result Description,
	// from `resultDescription` field in Azure Log Record
	attributesAzureResultDescription = "azure.result.description"
)

// Common Non-SemConv attributes that are used in "properties" fields across multiple
// Azure Log Record Categories
const (
	// OpenTelemetry attribute name for "Host" HTTP Header value
	attributeHTTPHeaderHost = "http.request.header.host"

	// OpenTelemetry attribute name for the WAF action taken on the request
	attributeSecurityRuleActionKey = "security_rule.action"

	// OpenTelemetry attribute name for the operations mode of the WAF policy
	attributeSecurityRuleRulesetModeKey = "security_rule.ruleset.mode"

	// OpenTelemetry attribute name for Error Code
	attributeErrorCode = "error.code"

	// OpenTelemetry attribute name for Azure HTTP Request Duration,
	// from `durationMs` field in Azure Log Record
	attributeAzureRequestDuration = "azure.request.duration"
)

var errNoTimestamp = errors.New("no valid time fields are set on Log record ('time', 'timestamp' or 'TimeGenerated')")

// azureLogRecord is a common interface for all category-specific structures
type azureLogRecord interface {
	GetResource() logsResourceAttributes
	GetTimestamp(formats ...string) (pcommon.Timestamp, error)
	GetLevel() (plog.SeverityNumber, string, bool)
	PutCommonAttributes(attrs pcommon.Map, body pcommon.Value)
	PutProperties(attrs pcommon.Map, body pcommon.Value) error
}

// azureLogRecordBase represents a single Azure log following the common schema:
// https://learn.microsoft.com/en-us/azure/azure-monitor/essentials/resource-logs-schema
// This schema are applicable to most Resource Logs and
// can be extended with additional fields for specific Log Categories
type azureLogRecordBase struct {
	Time              string       `json:"time"`          // most Categories use this field for timestamp
	TimeStamp         string       `json:"timestamp"`     // some Categories use this field for timestamp
	TimeGenerated     any          `json:"TimeGenerated"` // Log Analytics workspace data export, used when it is a string
	ResourceID        string       `json:"resourceId"`
	ResourceIDExport  any          `json:"_ResourceId"` // Log Analytics workspace data export, used when it is a string
	TenantID          string       `json:"tenantId"`
	OperationName     string       `json:"operationName"`
	OperationVersion  *string      `json:"operationVersion"`
	ResultType        *string      `json:"resultType"`
	ResultSignature   *string      `json:"resultSignature"`
	ResultDescription *string      `json:"resultDescription"`
	DurationMs        *json.Number `json:"durationMs"` // int
	CallerIPAddress   *string      `json:"callerIpAddress"`
	CorrelationID     *string      `json:"correlationId"`
	Level             *json.Number `json:"level"`
	Location          string       `json:"location"`
}

// GetResource returns resource attributes for the parsed Log Record
// As for now it includes ResourceID, TenantID and Location
func (r *azureLogRecordBase) GetResource() logsResourceAttributes {
	resourceID := r.ResourceID
	if resourceID == "" {
		resourceID, _ = r.ResourceIDExport.(string)
	}
	return logsResourceAttributes{
		ResourceID: resourceID,
		TenantID:   r.TenantID,
		Location:   r.Location,
	}
}

// GetTimestamp tries to parse timestamp from `time`, `timestamp` or `TimeGenerated` fields
// using provided list of time formats.
// If all fields are empty (undefined), or parsing failed - return an error
func (r *azureLogRecordBase) GetTimestamp(formats ...string) (pcommon.Timestamp, error) {
	time := r.Time
	if time == "" {
		time = r.TimeStamp
	}
	if time == "" {
		time, _ = r.TimeGenerated.(string)
	}
	if time == "" {
		return pcommon.Timestamp(0), errNoTimestamp
	}

	nanos, err := unmarshaler.AsTimestamp(time, formats...)
	if err != nil {
		return pcommon.Timestamp(0), fmt.Errorf("unable to convert value %q as timestamp: %w", time, err)
	}

	return nanos, nil
}

// GetLevel tries to convert the Log Level into OpenTelemetry SeverityNumber
// If level is not set - return SeverityNumberUnspecified and flag that level is not set
// If level is set, but invalid - return SeverityNumberUnspecified and flag that level is set
func (r *azureLogRecordBase) GetLevel() (plog.SeverityNumber, string, bool) {
	if r.Level == nil {
		return plog.SeverityNumberUnspecified, "", false
	}

	severity := asSeverity(*r.Level)
	// Saving original log.Level text,
	// not the internal OpenTelemetry SeverityNumber -> SeverityText mapping
	return severity, r.Level.String(), true
}

// PutCommonAttributes puts already parsed common attributes into provided Attributes Map/Body
func (r *azureLogRecordBase) PutCommonAttributes(attrs pcommon.Map, _ pcommon.Value) {
	// Common fields for all Azure Resource Log Categories should be
	// placed as attributes, no matter if we can map the category or not
	unmarshaler.AttrPutStrIf(attrs, unmarshaler.AttributeAzureOperationName, r.OperationName)
	unmarshaler.AttrPutStrPtrIf(attrs, attributeAzureOperationVersion, r.OperationVersion)
	unmarshaler.AttrPutStrPtrIf(attrs, attributeAzureResultType, r.ResultType)
	unmarshaler.AttrPutStrPtrIf(attrs, attributeAzureResultSignature, r.ResultSignature)
	unmarshaler.AttrPutStrPtrIf(attrs, attributesAzureResultDescription, r.ResultDescription)
	unmarshaler.AttrPutStrPtrIf(attrs, string(conventions.NetworkPeerAddressKey), r.CallerIPAddress)
	unmarshaler.AttrPutStrPtrIf(attrs, attributeAzureCorrelationID, r.CorrelationID)
	unmarshaler.AttrPutIntNumberPtrIf(attrs, attributeAzureOperationDuration, r.DurationMs)
	// Identity is NOT processed here. Each category-specific struct is
	// responsible for calling the appropriate identity parser in its own
	// PutCommonAttributes override, because the identity field has different
	// structures across Azure log categories (Activity, Storage, etc.).
}

// PutProperties puts already attributes from "properties" field into provided Attributes Map/Body
// MUST be implemented by each specific logCategory structure if "properties" field is expected there
func (*azureLogRecordBase) PutProperties(_ pcommon.Map, _ pcommon.Value) error {
	// By default - no "properties", so nothing to do here
	return nil
}

// azureLogRecordGeneric represents a single Azure log following the common schema,
// but has unknown for us Category.
// In this case we couldn't correctly map properties to attributes and simply copy them
// as-is to the attributes.
// Identity is not handled for unknown categories - each known category handles
// its own identity structure with a typed struct.
// It also covers Azure Monitor table records, like the Application Insights tables
// (AppTraces, AppEvents, ...), which carry their columns at the top level.
type azureLogRecordGeneric struct {
	azureLogRecordBase

	Message       any             `json:"Message"`
	SeverityLevel any             `json:"SeverityLevel"` // Application Insights, 0 (Verbose) to 4 (Critical)
	Properties    json.RawMessage `json:"properties"`

	// top level fields outside the common schema, kept as attributes
	columns map[string]any
}

// genericKnownFields are the lowercased top level fields that are mapped elsewhere
var genericKnownFields = map[string]bool{
	"time": true, "timestamp": true, "timegenerated": true, "resourceid": true, "_resourceid": true,
	"tenantid": true, "operationname": true, "operationversion": true, "resulttype": true,
	"resultsignature": true, "resultdescription": true, "calleripaddress": true, "correlationid": true,
	"level": true, "location": true, "category": true, "type": true, "identity": true,
	"message": true, "properties": true,
}

var genericColumnsJSON = jsoniter.Config{UseNumber: true}.Froze()

// isTableRecord tells whether the record comes from a Log Analytics workspace data export.
// Its `TenantId` column holds the workspace ID, not the tenant ID.
func (r *azureLogRecordGeneric) isTableRecord() bool {
	return r.TimeGenerated != nil || r.ResourceIDExport != nil
}

// GetResource does not take the tenant ID from table records, whose `TenantId` is the workspace ID
func (r *azureLogRecordGeneric) GetResource() logsResourceAttributes {
	resource := r.azureLogRecordBase.GetResource()
	if r.isTableRecord() {
		resource.TenantID = ""
	}
	return resource
}

// GetLevel uses `Level` when it is set, and `SeverityLevel` otherwise
func (r *azureLogRecordGeneric) GetLevel() (plog.SeverityNumber, string, bool) {
	if r.Level != nil {
		return r.azureLogRecordBase.GetLevel()
	}
	if severity, name, ok := r.appInsightsSeverity(); ok {
		return severity, name, true
	}
	return r.azureLogRecordBase.GetLevel()
}

func (r *azureLogRecordGeneric) appInsightsSeverity() (plog.SeverityNumber, string, bool) {
	var level string
	switch v := r.SeverityLevel.(type) {
	case float64:
		level = strconv.FormatFloat(v, 'f', -1, 64)
	case string:
		level = strings.TrimSpace(v)
	default:
		return plog.SeverityNumberUnspecified, "", false
	}
	switch level {
	case "0":
		return plog.SeverityNumberDebug, "Verbose", true
	case "1":
		return plog.SeverityNumberInfo, "Information", true
	case "2":
		return plog.SeverityNumberWarn, "Warning", true
	case "3":
		return plog.SeverityNumberError, "Error", true
	case "4":
		return plog.SeverityNumberFatal, "Critical", true
	default:
		return plog.SeverityNumberUnspecified, "", false
	}
}

func (r *azureLogRecordGeneric) PutCommonAttributes(attrs pcommon.Map, body pcommon.Value) {
	r.azureLogRecordBase.PutCommonAttributes(attrs, body)
	if r.Message != nil {
		putRawValue(body, r.Message)
	}
}

// putColumns puts top level fields outside the common schema into attributes.
// A field whose name is already taken is dropped and reported in the returned error
func (r *azureLogRecordGeneric) putColumns(attrs pcommon.Map) error {
	_, _, severityMapped := r.appInsightsSeverity()
	severityMapped = severityMapped && r.Level == nil
	_, durationMapped := attrs.Get(attributeAzureOperationDuration)
	var dropped []string
	for name, value := range r.columns {
		lowercaseName := strings.ToLower(name)
		if (genericKnownFields[lowercaseName] && (lowercaseName != "tenantid" || !r.isTableRecord())) ||
			(lowercaseName == "severitylevel" && severityMapped) ||
			(lowercaseName == "durationms" && durationMapped) {
			continue
		}
		if _, exists := attrs.Get(name); exists {
			dropped = append(dropped, name)
			continue
		}
		putRawValue(attrs.PutEmpty(name), value)
	}
	if len(dropped) > 0 {
		slices.Sort(dropped)
		return fmt.Errorf("dropped top level fields with the same name as an existing attribute: %s", strings.Join(dropped, ", "))
	}
	return nil
}

func putRawValue(dest pcommon.Value, value any) {
	if err := dest.FromRaw(rawJSONValue(value)); err != nil {
		dest.SetStr(fmt.Sprintf("%v", value))
	}
}

// rawJSONValue converts json.Number values, which pcommon.Value.FromRaw does not accept
func rawJSONValue(value any) any {
	switch v := value.(type) {
	case json.Number:
		if i, err := v.Int64(); err == nil {
			return i
		}
		if !strings.ContainsAny(v.String(), ".eE") {
			// an integer outside the int64 range, kept as is instead of rounded
			return v.String()
		}
		if f, err := v.Float64(); err == nil {
			return f
		}
		return v.String()
	case map[string]any:
		converted := make(map[string]any, len(v))
		for key, item := range v {
			converted[key] = rawJSONValue(item)
		}
		return converted
	case []any:
		converted := make([]any, len(v))
		for i, item := range v {
			converted[i] = rawJSONValue(item)
		}
		return converted
	default:
		return v
	}
}

func (r *azureLogRecordGeneric) PutProperties(attrs pcommon.Map, body pcommon.Value) (err error) {
	defer func() { err = errors.Join(err, r.putColumns(attrs)) }()

	var properties map[string]any

	if len(r.Properties) == 0 {
		// Nothing to parse
		return nil
	}

	// We expect "properties" to be a correct JSON object in most cases,
	// so we'll try to parse it as JSON here
	// If parsing will fail - we will put value of "properties" field
	// into `azure.properties` Attribute and return parse error to caller
	if err := jsoniter.ConfigFastest.Unmarshal(r.Properties, &properties); err != nil {
		attrs.PutStr(attributesAzureProperties, string(r.Properties))
		return fmt.Errorf("failed to parse Azure Logs 'properties' field as JSON: %w", err)
	}

	// Put everything into attributes
	for k, v := range properties {
		switch k {
		case "Message", "message":
			if err := body.FromRaw(v); err != nil {
				body.SetStr(fmt.Sprintf("%v", v))
			}
		case "correlationId":
			value := attrs.PutEmpty(attributeAzureCorrelationID)
			if err := value.FromRaw(v); err != nil {
				value.SetStr(fmt.Sprintf("%v", v))
			}
		case "duration":
			value := attrs.PutEmpty(attributeAzureOperationDuration)
			if err := value.FromRaw(v); err != nil {
				value.SetStr(fmt.Sprintf("%v", v))
			}
		default:
			// Keep all other fields as-is
			value := attrs.PutEmpty(k)
			if err := value.FromRaw(v); err != nil {
				value.SetStr(fmt.Sprintf("%v", v))
			}
		}
	}

	return nil
}

// processLogRecord tries to parse incoming record based of provided logCategory
func processLogRecord(logCategory string, record []byte) (azureLogRecord, error) {
	var parsed azureLogRecord

	switch logCategory {
	case categoryApplicationGatewayAccessLog:
		parsed = new(azureApplicationGatewayAccessLog)
	case categoryApplicationGatewayPerformanceLog:
		parsed = new(azureApplicationGatewayPerformanceLog)
	case categoryApplicationGatewayFirewallLog:
		parsed = new(azureApplicationGatewayFirewallLog)
	case categoryAppServiceAppLogs:
		parsed = new(azureAppServiceAppLog)
	case categoryAppServiceAuditLogs:
		parsed = new(azureAppServiceAuditLog)
	case categoryAppServiceAuthenticationLogs:
		parsed = new(azureAppServiceAuthenticationLog)
	case categoryAppServiceConsoleLogs:
		parsed = new(azureAppServiceConsoleLog)
	case categoryAppServiceHTTPLogs:
		parsed = new(azureAppServiceHTTPLog)
	case categoryAppServiceIPSecAuditLogs:
		parsed = new(azureAppServiceIPSecAuditLog)
	case categoryAppServicePlatformLogs:
		parsed = new(azureAppServicePlatformLog)
	case categoryAppServiceFileAuditLogs:
		parsed = new(azureAppServiceFileAuditLog)
	case categoryAzureCdnAccessLog:
		parsed = new(azureHTTPAccessLog)
	case categoryAzureMSApplicationMetricsLog:
		parsed = new(azureMSApplicationMetricsLog)
	case categoryAzureMSDiagnosticErrorLog:
		parsed = new(azureMSDiagnosticErrorLog)
	case categoryAzureMSOperationalLog:
		parsed = new(azureMSOperationalLog)
	case categoryAzureMSRuntimeAuditLog:
		parsed = new(azureMSRuntimeAuditLog)
	case categoryAzureMSVNetAndIPFilteringLog:
		parsed = new(azureMSVNetAndIPFilteringLog)
	case categoryDataFactoryActivityRuns:
		parsed = new(azureDataFactoryActivityRunsLog)
	case categoryDataFactoryPipelineRuns:
		parsed = new(azureDataFactoryPipelineRunsLog)
	case categoryDataFactoryTriggerRuns:
		parsed = new(azureDataFactoryTriggerRunsLog)
	case categoryFrontDoorAccessLog:
		parsed = new(azureHTTPAccessLog)
	case categoryFrontDoorHealthProbeLog:
		parsed = new(frontDoorHealthProbeLog)
	case categoryFrontdoorWebApplicationFirewallLog:
		parsed = new(frontDoorWAFLog)
	case categoryFunctionAppLogs:
		parsed = new(azureFunctionAppLog)
	// StorageRead, StorageWrite, StorageDelete share the same properties,
	// called StorageBlobLogs, see https://learn.microsoft.com/en-us/azure/azure-monitor/reference/tables/storagebloblogs
	case categoryStorageRead, categoryStorageWrite, categoryStorageDelete:
		parsed = new(azureStorageBlobLog)
	case categoryAdministrative:
		parsed = new(azureAdministrativeLog)
	case categoryAlert:
		parsed = new(azureAlertLog)
	case categoryAutoscale:
		parsed = new(azureAutoscaleLog)
	case categorySecurity:
		parsed = new(azureSecurityLog)
	case categoryPolicy:
		parsed = new(azurePolicyLog)
	case categoryServiceHealth:
		parsed = new(azureServiceHealthLog)
	case categoryRecommendation:
		parsed = new(azureRecommendationLog)
	case categoryResourceHealth:
		parsed = new(azureResourceHealthLog)
	default:
		parsed = new(azureLogRecordGeneric)
	}

	// Unfortunately, "goccy/go-json" has a bug with case-insensitive key matching
	// for nested structures, so we have to use jsoniter here
	// see https://github.com/goccy/go-json/issues/470
	if err := jsoniter.ConfigFastest.Unmarshal(record, parsed); err != nil {
		return nil, fmt.Errorf("JSON parse failed: %w", err)
	}
	if generic, ok := parsed.(*azureLogRecordGeneric); ok {
		if err := genericColumnsJSON.Unmarshal(record, &generic.columns); err != nil {
			return nil, fmt.Errorf("JSON parse failed: %w", err)
		}
	}

	return parsed, nil
}
