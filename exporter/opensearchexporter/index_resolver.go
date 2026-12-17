// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package opensearchexporter // import "github.com/open-telemetry/opentelemetry-collector-contrib/exporter/opensearchexporter"

import (
	"regexp"
	"strings"
	"time"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.uber.org/zap"
)

// indexResolver handles dynamic index name resolution for logs and traces
type indexResolver struct {
	placeholderPattern *regexp.Regexp
	defaultPrefix      string
	defaultDataset     string
	defaultNamespace   string
	logger             *zap.Logger
}

// newIndexResolver creates a new index resolver instance
func newIndexResolver(defaultPrefix, defaultDataset, defaultNamespace string, logger *zap.Logger) *indexResolver {
	return &indexResolver{
		placeholderPattern: regexp.MustCompile(`%\{([^}]+)\}`),
		defaultPrefix:      defaultPrefix,
		defaultDataset:     defaultDataset,
		defaultNamespace:   defaultNamespace,
		logger:             logger,
	}
}

// getDefaultIndexName provides default index naming for backward compatibility
func (r *indexResolver) getDefaultIndexName() string {
	parts := []string{r.defaultPrefix}
	if r.defaultDataset != "" {
		parts = append(parts, r.defaultDataset)
	}
	if r.defaultNamespace != "" {
		parts = append(parts, r.defaultNamespace)
	}
	return strings.Join(parts, "-")
}

// extractPlaceholderKeys extracts unique placeholder keys from the index pattern
func (r *indexResolver) extractPlaceholderKeys(template string) []string {
	matches := r.placeholderPattern.FindAllStringSubmatch(template, -1)
	keySet := make(map[string]bool)
	for _, match := range matches {
		if len(match) > 1 {
			keySet[match[1]] = true
		}
	}
	keys := make([]string, 0, len(keySet))
	for key := range keySet {
		keys = append(keys, key)
	}
	return keys
}

// collectResourceAttributes collects resource attributes for the specified keys
func (*indexResolver) collectResourceAttributes(resource pcommon.Resource, keys []string) map[string]string {
	attrs := make(map[string]string)
	for _, key := range keys {
		if v, ok := resource.Attributes().Get(key); ok {
			attrs[key] = v.AsString()
		}
	}
	return attrs
}

// collectScopeAttributes collects scope attributes (including scope.name and scope.version) for the specified keys
func (*indexResolver) collectScopeAttributes(scope pcommon.InstrumentationScope, keys []string) map[string]string {
	attrs := make(map[string]string)
	for _, key := range keys {
		switch key {
		case "scope.name":
			if scope.Name() != "" {
				attrs[key] = scope.Name()
			}
		case "scope.version":
			if scope.Version() != "" {
				attrs[key] = scope.Version()
			}
		default:
			if v, ok := scope.Attributes().Get(key); ok {
				attrs[key] = v.AsString()
			}
		}
	}
	return attrs
}

// resolveIndexName handles the common logic for resolving index names with placeholders
func (r *indexResolver) resolveIndexName(indexPattern, fallback string, itemAttrs pcommon.Map, keys []string, scopeAttributes, resourceAttributes map[string]string, timeSuffix string) string {
	if indexPattern == "" {
		return r.getDefaultIndexName() + timeSuffix
	}
	itemAttributes := make(map[string]string)
	for _, key := range keys {
		if v, ok := itemAttrs.Get(key); ok {
			itemAttributes[key] = v.AsString()
		}
	}
	var indexName strings.Builder
	last := 0
	for _, m := range r.placeholderPattern.FindAllStringSubmatchIndex(indexPattern, -1) {
		indexName.WriteString(indexPattern[last:m[0]])
		atStart := isIndexNameStart(indexName.String())
		indexName.WriteString(r.resolvePlaceholder(indexPattern[m[2]:m[3]], fallback, atStart, itemAttributes, scopeAttributes, resourceAttributes))
		last = m[1]
	}
	indexName.WriteString(indexPattern[last:])

	return indexName.String() + timeSuffix
}

// resolvePlaceholder returns the first valid value for key from the item, scope and
// resource attributes (in that precedence order), or the fallback if none is valid.
// Each value that is present but invalid is logged at debug level.
func (r *indexResolver) resolvePlaceholder(key, fallback string, atStart bool, itemAttrs, scopeAttrs, resourceAttrs map[string]string) string {
	levels := [...]struct {
		name  string
		attrs map[string]string
	}{{"item", itemAttrs}, {"scope", scopeAttrs}, {"resource", resourceAttrs}}
	for _, level := range levels {
		val, ok := level.attrs[key]
		if !ok {
			continue
		}
		if isValidIndexSegment(val, atStart) {
			return val
		}
		if ce := r.logger.Check(zap.DebugLevel, "Skipping attribute value that is not a valid index name segment"); ce != nil {
			ce.Write(zap.String("key", key), zap.String("value", val), zap.String("level", level.name))
		}
	}
	if fallback != "" {
		return fallback
	}
	return "unknown"
}

// isIndexNameStart reports whether a value written after prefix begins the index
// name OpenSearch validates. A leading `<` in the pattern makes the name a
// date-math expression, whose evaluated name starts after the `<`.
func isIndexNameStart(prefix string) bool {
	return prefix == "" || prefix == "<"
}

// calculateTimeSuffix calculates the time suffix string for the given format and timestamp
func (*indexResolver) calculateTimeSuffix(timeFormat string, timestamp time.Time) string {
	if timeFormat != "" {
		return "-" + timestamp.Format(convertGoTimeFormat(timeFormat))
	}
	return ""
}

const (
	// maxIndexNameBytes is the OpenSearch limit on the UTF-8 length of an index name.
	maxIndexNameBytes = 255
	// invalidIndexSegmentChars are the characters OpenSearch forbids in index
	// names, plus `{` and `}`, which delimit date-math expressions.
	invalidIndexSegmentChars = "\\/*?\"<>| ,#:{}"
	// invalidIndexStartChars are the characters an index name must not start with.
	invalidIndexStartChars = "_-+"
)

// isValidIndexSegment reports whether val passes OpenSearch's index name rules,
// plus `{`/`}`, which delimit date math. atStart reports whether val begins the
// index name, where the leading-character rules also apply.
func isValidIndexSegment(val string, atStart bool) bool {
	if val == "" || len(val) > maxIndexNameBytes {
		return false
	}
	if val != strings.ToLower(val) ||
		strings.ContainsAny(val, invalidIndexSegmentChars) ||
		strings.Contains(val, "..") ||
		val[0] == '.' {
		return false
	}
	return !atStart || !strings.ContainsRune(invalidIndexStartChars, rune(val[0]))
}

// convertGoTimeFormat converts a Java-style date format to Go's time format
func convertGoTimeFormat(format string) string {
	// Support yyyy, yy, MM, dd, HH, mm, ss -> 2006, 06, 01, 02, 15, 04, 05
	f := format
	f = strings.ReplaceAll(f, "yyyy", "2006")
	f = strings.ReplaceAll(f, "yy", "06")
	f = strings.ReplaceAll(f, "MM", "01")
	f = strings.ReplaceAll(f, "dd", "02")
	f = strings.ReplaceAll(f, "HH", "15")
	f = strings.ReplaceAll(f, "mm", "04")
	f = strings.ReplaceAll(f, "ss", "05")
	return f
}
