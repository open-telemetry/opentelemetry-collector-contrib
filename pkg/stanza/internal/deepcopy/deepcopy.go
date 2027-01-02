// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

// Package deepcopy copies the values that entry fields hold.
package deepcopy // import "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/internal/deepcopy"

// Value returns a copy of v that shares no map[string]any or []any with v.
// Fields are addressed through map[string]any, and []any can hold more of them.
// Any other value is returned unchanged, so it keeps its type.
func Value(v any) any {
	switch value := v.(type) {
	case map[string]any:
		m := make(map[string]any, len(value))
		for k, elem := range value {
			m[k] = Value(elem)
		}
		return m
	case []any:
		s := make([]any, len(value))
		for i, elem := range value {
			s[i] = Value(elem)
		}
		return s
	default:
		return v
	}
}
