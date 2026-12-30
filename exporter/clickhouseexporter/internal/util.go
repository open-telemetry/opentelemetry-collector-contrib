// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package internal // import "github.com/open-telemetry/opentelemetry-collector-contrib/exporter/clickhouseexporter/internal"

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"

	"github.com/ClickHouse/clickhouse-go/v2/lib/column"
	"github.com/ClickHouse/clickhouse-go/v2/lib/column/orderedmap"
	"go.opentelemetry.io/collector/pdata/pcommon"
	conventions "go.opentelemetry.io/otel/semconv/v1.45.0"
)

func GetServiceName(resAttr pcommon.Map) string {
	if v, ok := resAttr.Get(string(conventions.ServiceNameKey)); ok {
		return v.AsString()
	}

	return ""
}

func AttributesToMap(attributes pcommon.Map) column.IterableOrderedMap {
	return orderedmap.CollectN(func(yield func(string, string) bool) {
		attributes.Range(func(k string, v pcommon.Value) bool {
			return yield(k, v.AsString())
		})
	}, attributes.Len())
}

// AttributesToJSON marshals attributes into a JSON object.
// If nestedAsStrings is true, maps and slices holding maps or slices are written as their JSON string,
// so each attribute is stored as a single path of a JSON column.
func AttributesToJSON(m pcommon.Map, nestedAsStrings bool) ([]byte, error) {
	if !nestedAsStrings {
		return json.Marshal(m.AsRaw())
	}

	var (
		buf bytes.Buffer
		enc *json.Encoder
		err error
	)
	raw := make(map[string]any, m.Len())
	m.Range(func(k string, v pcommon.Value) bool {
		if !isNestedValue(v) {
			raw[k] = v.AsRaw()
			return true
		}

		// Same encoding as Value.AsString, which drops encoding errors such as a nested NaN.
		if enc == nil {
			enc = json.NewEncoder(&buf)
			enc.SetEscapeHTML(false)
		}
		buf.Reset()
		if err = enc.Encode(v.AsRaw()); err != nil {
			return false
		}
		buf.Truncate(buf.Len() - 1) // Encode appends a newline.
		raw[k] = buf.String()
		return true
	})
	if err != nil {
		return nil, err
	}

	return json.Marshal(raw)
}

func isNestedValue(v pcommon.Value) bool {
	switch v.Type() {
	case pcommon.ValueTypeMap:
		return true
	case pcommon.ValueTypeSlice:
		s := v.Slice()
		for i := range s.Len() {
			if t := s.At(i).Type(); t == pcommon.ValueTypeMap || t == pcommon.ValueTypeSlice {
				return true
			}
		}
		return false
	default:
		return false
	}
}

// UniqueAttributeKeys returns the sorted, unique keys of attributes as they are stored by AttributesToJSON.
// Nested map keys are flattened into paths, unless nestedAsStrings is true.
func UniqueAttributeKeys(m pcommon.Map, nestedAsStrings bool) []string {
	if !nestedAsStrings {
		return UniqueFlattenedAttributes(m)
	}

	mLen := m.Len()
	if mLen == 0 {
		return nil
	}

	keys := make([]string, 0, mLen)
	m.Range(func(k string, _ pcommon.Value) bool {
		keys = append(keys, k)
		return true
	})
	slices.Sort(keys)

	return slices.Compact(keys)
}

// UniqueFlattenedAttributes converts a pcommon.Map into a slice of attributes. Paths are flattened and sorted.
func UniqueFlattenedAttributes(m pcommon.Map) []string {
	mLen := m.Len()
	if mLen == 0 {
		return nil
	}

	pathsSet := make(map[string]struct{}, mLen)
	paths := make([]string, 0, mLen)

	uniqueFlattenedAttributesNested("", &pathsSet, &paths, m)
	slices.Sort(paths)

	return paths
}

func uniqueFlattenedAttributesNested(pathPrefix string, pathsSet *map[string]struct{}, paths *[]string, m pcommon.Map) {
	m.Range(func(path string, v pcommon.Value) bool {
		if pathPrefix != "" {
			var b strings.Builder
			b.WriteString(pathPrefix)
			b.WriteRune('.')
			b.WriteString(path)
			path = b.String()
		}

		if v.Type() == pcommon.ValueTypeMap {
			uniqueFlattenedAttributesNested(path, pathsSet, paths, v.Map())
		} else if _, ok := (*pathsSet)[path]; !ok {
			(*pathsSet)[path] = struct{}{}
			*paths = append(*paths, path)
		}

		return true
	})
}
