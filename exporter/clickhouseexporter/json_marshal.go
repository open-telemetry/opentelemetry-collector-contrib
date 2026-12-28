// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package clickhouseexporter // import "github.com/open-telemetry/opentelemetry-collector-contrib/exporter/clickhouseexporter"

import (
	"encoding/json"
	"math"

	"go.opentelemetry.io/collector/pdata/pcommon"
)

// marshalAttributesJSON marshals pcommon.Map attributes to JSON while converting
// non-finite IEEE-754 floats (NaN, +Inf, -Inf) into OTLP JSON string tokens so
// encoding/json does not fail the batch.
func marshalAttributesJSON(attrs pcommon.Map) ([]byte, error) {
	return json.Marshal(sanitizeNonFinite(attrs.AsRaw()))
}

func sanitizeNonFinite(v any) any {
	switch val := v.(type) {
	case float64:
		switch {
		case math.IsNaN(val):
			return "NaN"
		case math.IsInf(val, 1):
			return "Infinity"
		case math.IsInf(val, -1):
			return "-Infinity"
		}
		return val
	case float32:
		f := float64(val)
		switch {
		case math.IsNaN(f):
			return "NaN"
		case math.IsInf(f, 1):
			return "Infinity"
		case math.IsInf(f, -1):
			return "-Infinity"
		}
		return val
	case map[string]any:
		out := make(map[string]any, len(val))
		for k, item := range val {
			out[k] = sanitizeNonFinite(item)
		}
		return out
	case []any:
		out := make([]any, len(val))
		for i, item := range val {
			out[i] = sanitizeNonFinite(item)
		}
		return out
	default:
		return v
	}
}
