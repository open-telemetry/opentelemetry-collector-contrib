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
	raw := attrs.AsRaw()
	sanitizeNonFiniteMap(raw)
	return json.Marshal(raw)
}

// sanitizeNonFiniteMap mutates the fresh map returned by pcommon.Map.AsRaw in place
// so non-finite floats become OTLP JSON strings without extra container allocations.
func sanitizeNonFiniteMap(m map[string]any) {
	for k, item := range m {
		if sanitized, changed := sanitizeNonFiniteValue(item); changed {
			m[k] = sanitized
		}
	}
}

func sanitizeNonFiniteValue(v any) (any, bool) {
	switch val := v.(type) {
	case float64:
		switch {
		case math.IsNaN(val):
			return "NaN", true
		case math.IsInf(val, 1):
			return "Infinity", true
		case math.IsInf(val, -1):
			return "-Infinity", true
		}
		return nil, false
	case float32:
		f := float64(val)
		switch {
		case math.IsNaN(f):
			return "NaN", true
		case math.IsInf(f, 1):
			return "Infinity", true
		case math.IsInf(f, -1):
			return "-Infinity", true
		}
		return nil, false
	case map[string]any:
		sanitizeNonFiniteMap(val)
		return nil, false
	case []any:
		for i, item := range val {
			if sanitized, changed := sanitizeNonFiniteValue(item); changed {
				val[i] = sanitized
			}
		}
		return nil, false
	default:
		return nil, false
	}
}
