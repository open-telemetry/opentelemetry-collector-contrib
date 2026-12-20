// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package opensearchexporter

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

func TestIndexResolver_ResolveIndex(t *testing.T) {
	resolver := newIndexResolver("ss4o_logs", "default", "namespace", zap.NewNop())
	ts := time.Date(2025, 6, 7, 0, 0, 0, 0, time.UTC)

	tests := []struct {
		name          string
		indexPattern  string
		fallback      string
		timeFormat    string
		resourceAttrs map[string]string
		scopeAttrs    map[string]string
		itemAttrs     map[string]string
		expected      string
	}{
		{
			name:          "service name",
			indexPattern:  "otel-%{service.name}",
			fallback:      "default-service",
			timeFormat:    "yyyy.MM.dd",
			resourceAttrs: map[string]string{"service.name": "myservice"},
			expected:      "otel-myservice-2025.06.07",
		},
		{
			name:          "missing service name",
			indexPattern:  "otel-%{service.name}",
			fallback:      "default-service",
			timeFormat:    "yyyy.MM.dd",
			resourceAttrs: map[string]string{},
			expected:      "otel-default-service-2025.06.07",
		},
		{
			name:          "no time format",
			indexPattern:  "otel-%{service.name}",
			fallback:      "default-service",
			timeFormat:    "",
			resourceAttrs: map[string]string{"service.name": "myservice"},
			expected:      "otel-myservice",
		},
		{
			name:          "empty index",
			indexPattern:  "",
			fallback:      "",
			timeFormat:    "yyyy.MM.dd",
			resourceAttrs: map[string]string{"service.name": "myservice"},
			expected:      "ss4o_logs-default-namespace-2025.06.07",
		},
		{
			name:          "custom attribute",
			indexPattern:  "otel-%{custom.label}",
			fallback:      "fallback",
			timeFormat:    "yyyy.MM.dd",
			resourceAttrs: map[string]string{"custom.label": "myapp"},
			expected:      "otel-myapp-2025.06.07",
		},
		{
			name:          "unknown placeholder",
			indexPattern:  "otel-%{nonexistent}",
			fallback:      "",
			timeFormat:    "yyyy.MM.dd",
			resourceAttrs: map[string]string{},
			expected:      "otel-unknown-2025.06.07",
		},
		{
			name:          "multiple placeholders",
			indexPattern:  "%{service.name}-%{env}-logs",
			fallback:      "default",
			timeFormat:    "yyyy.MM.dd",
			resourceAttrs: map[string]string{"service.name": "myservice", "env": "prod"},
			expected:      "myservice-prod-logs-2025.06.07",
		},
		{
			name:          "multiple placeholders with fallback",
			indexPattern:  "%{service.name}-%{missing}-logs",
			fallback:      "fallback",
			timeFormat:    "yyyy.MM.dd",
			resourceAttrs: map[string]string{"service.name": "myservice"},
			expected:      "myservice-fallback-logs-2025.06.07",
		},
		{
			name:          "attribute precedence item over scope",
			indexPattern:  "test-%{key}",
			fallback:      "",
			timeFormat:    "",
			resourceAttrs: map[string]string{"key": "resource"},
			scopeAttrs:    map[string]string{"key": "scope"},
			itemAttrs:     map[string]string{"key": "item"},
			expected:      "test-item",
		},
		{
			name:          "attribute precedence scope over resource",
			indexPattern:  "test-%{key}",
			fallback:      "",
			timeFormat:    "",
			resourceAttrs: map[string]string{"key": "resource"},
			scopeAttrs:    map[string]string{"key": "scope"},
			itemAttrs:     map[string]string{},
			expected:      "test-scope",
		},
		{
			name:          "attribute precedence resource",
			indexPattern:  "test-%{key}",
			fallback:      "",
			timeFormat:    "",
			resourceAttrs: map[string]string{"key": "resource"},
			scopeAttrs:    map[string]string{},
			itemAttrs:     map[string]string{},
			expected:      "test-resource",
		},
		{
			name:          "scope name",
			indexPattern:  "test-%{scope.name}",
			fallback:      "",
			timeFormat:    "",
			resourceAttrs: map[string]string{},
			scopeAttrs:    map[string]string{"scope.name": "my.scope"},
			itemAttrs:     map[string]string{},
			expected:      "test-my.scope",
		},
		{
			name:          "scope version",
			indexPattern:  "test-%{scope.version}",
			fallback:      "",
			timeFormat:    "",
			resourceAttrs: map[string]string{},
			scopeAttrs:    map[string]string{"scope.version": "1.0.0"},
			itemAttrs:     map[string]string{},
			expected:      "test-1.0.0",
		},
		{
			name:          "path traversal falls back to configured fallback",
			indexPattern:  "otel-%{tenant}",
			fallback:      "default-tenant",
			timeFormat:    "",
			resourceAttrs: map[string]string{"tenant": "../../system"},
			expected:      "otel-default-tenant",
		},
		{
			name:          "double dot falls back to unknown",
			indexPattern:  "otel-%{tenant}",
			fallback:      "",
			timeFormat:    "",
			resourceAttrs: map[string]string{"tenant": ".."},
			expected:      "otel-unknown",
		},
		{
			name:          "leading dot targets system index and is rejected",
			indexPattern:  "otel-%{tenant}",
			fallback:      "fallback",
			timeFormat:    "",
			resourceAttrs: map[string]string{"tenant": ".kibana"},
			expected:      "otel-fallback",
		},
		{
			name:          "forbidden slash falls back",
			indexPattern:  "otel-%{tenant}",
			fallback:      "fallback",
			timeFormat:    "",
			resourceAttrs: map[string]string{"tenant": "my/tenant"},
			expected:      "otel-fallback",
		},
		{
			name:          "backslash falls back",
			indexPattern:  "otel-%{tenant}",
			fallback:      "fallback",
			timeFormat:    "",
			resourceAttrs: map[string]string{"tenant": "my\\tenant"},
			expected:      "otel-fallback",
		},
		{
			name:          "space falls back",
			indexPattern:  "otel-%{tenant}",
			fallback:      "fallback",
			timeFormat:    "",
			resourceAttrs: map[string]string{"tenant": "my tenant"},
			expected:      "otel-fallback",
		},
		{
			name:          "uppercase falls back",
			indexPattern:  "otel-%{tenant}",
			fallback:      "fallback",
			timeFormat:    "",
			resourceAttrs: map[string]string{"tenant": "MyTenant"},
			expected:      "otel-fallback",
		},
		{
			name:          "angle-bracketed value at start falls back",
			indexPattern:  "%{tenant}",
			fallback:      "fallback",
			timeFormat:    "",
			resourceAttrs: map[string]string{"tenant": "<.kibana>"},
			expected:      "fallback",
		},
		{
			name:          "angle brackets split over placeholders fall back",
			indexPattern:  "%{tenant}-%{env}",
			fallback:      "fallback",
			timeFormat:    "",
			resourceAttrs: map[string]string{"tenant": "<.kibana", "env": "prod>"},
			expected:      "fallback-fallback",
		},
		{
			name:          "escaped dot in date math pattern falls back",
			indexPattern:  "<%{tenant}-{now/d}>",
			fallback:      "fallback",
			timeFormat:    "",
			resourceAttrs: map[string]string{"tenant": "\\.kibana"},
			expected:      "<fallback-{now/d}>",
		},
		{
			name:          "braces in date math pattern fall back",
			indexPattern:  "<%{tenant}-{now/d}>",
			fallback:      "fallback",
			timeFormat:    "",
			resourceAttrs: map[string]string{"tenant": "{now{'.kibana'}}"},
			expected:      "<fallback-{now/d}>",
		},
		{
			name:          "valid value in date math pattern is substituted",
			indexPattern:  "<%{tenant}-{now/d}>",
			fallback:      "fallback",
			timeFormat:    "",
			resourceAttrs: map[string]string{"tenant": "team-a"},
			expected:      "<team-a-{now/d}>",
		},
		{
			name:          "leading dash at start of name falls back",
			indexPattern:  "%{tenant}-logs",
			fallback:      "fallback",
			timeFormat:    "",
			resourceAttrs: map[string]string{"tenant": "-tenant"},
			expected:      "fallback-logs",
		},
		{
			name:          "leading underscore at start of date math name falls back",
			indexPattern:  "<%{tenant}-{now/d}>",
			fallback:      "fallback",
			timeFormat:    "",
			resourceAttrs: map[string]string{"tenant": "_tenant"},
			expected:      "<fallback-{now/d}>",
		},
		{
			name:          "leading plus at start of name falls back",
			indexPattern:  "%{tenant}",
			fallback:      "fallback",
			timeFormat:    "",
			resourceAttrs: map[string]string{"tenant": "+tenant"},
			expected:      "fallback",
		},
		{
			name:          "leading dash after a literal prefix is substituted",
			indexPattern:  "otel-%{tenant}",
			fallback:      "fallback",
			timeFormat:    "",
			resourceAttrs: map[string]string{"tenant": "-tenant"},
			expected:      "otel--tenant",
		},
		{
			name:          "leading underscore after another placeholder is substituted",
			indexPattern:  "%{app}%{tenant}",
			fallback:      "fallback",
			timeFormat:    "",
			resourceAttrs: map[string]string{"app": "app", "tenant": "_tenant"},
			expected:      "app_tenant",
		},
		{
			name:          "hash falls back",
			indexPattern:  "otel-%{tenant}",
			fallback:      "fallback",
			timeFormat:    "",
			resourceAttrs: map[string]string{"tenant": "team#a"},
			expected:      "otel-fallback",
		},
		{
			name:          "colon falls back",
			indexPattern:  "otel-%{tenant}",
			fallback:      "fallback",
			timeFormat:    "",
			resourceAttrs: map[string]string{"tenant": "cluster:index"},
			expected:      "otel-fallback",
		},
		{
			name:          "value longer than 255 bytes falls back",
			indexPattern:  "otel-%{tenant}",
			fallback:      "fallback",
			timeFormat:    "",
			resourceAttrs: map[string]string{"tenant": strings.Repeat("a", 256)},
			expected:      "otel-fallback",
		},
		{
			name:          "value of exactly 255 bytes is substituted",
			indexPattern:  "%{tenant}",
			fallback:      "fallback",
			timeFormat:    "",
			resourceAttrs: map[string]string{"tenant": strings.Repeat("a", 255)},
			expected:      strings.Repeat("a", 255),
		},
		{
			name:          "empty value falls back",
			indexPattern:  "otel-%{tenant}",
			fallback:      "fallback",
			timeFormat:    "",
			resourceAttrs: map[string]string{"tenant": ""},
			expected:      "otel-fallback",
		},
		{
			name:          "invalid item and scope values fall through to valid resource value",
			indexPattern:  "%{tenant}",
			fallback:      "fallback",
			timeFormat:    "",
			resourceAttrs: map[string]string{"tenant": "resource-tenant"},
			scopeAttrs:    map[string]string{"tenant": "Scope-Tenant"},
			itemAttrs:     map[string]string{"tenant": "<.kibana>"},
			expected:      "resource-tenant",
		},
		{
			name:         "pattern without placeholders is unchanged",
			indexPattern: "otel-static",
			fallback:     "fallback",
			timeFormat:   "yyyy.MM.dd",
			expected:     "otel-static-2025.06.07",
		},
		{
			name:          "invalid item value falls through to valid scope value",
			indexPattern:  "otel-%{tenant}",
			fallback:      "fallback",
			timeFormat:    "",
			resourceAttrs: map[string]string{"tenant": "resource-tenant"},
			scopeAttrs:    map[string]string{"tenant": "scope-tenant"},
			itemAttrs:     map[string]string{"tenant": "../../system"},
			expected:      "otel-scope-tenant",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			keys := resolver.extractPlaceholderKeys(tt.indexPattern)
			itemMap := pcommon.NewMap()
			for k, v := range tt.itemAttrs {
				itemMap.PutStr(k, v)
			}
			timeSuffix := resolver.calculateTimeSuffix(tt.timeFormat, ts)
			index := resolver.resolveIndexName(tt.indexPattern, tt.fallback, itemMap, keys, tt.scopeAttrs, tt.resourceAttrs, timeSuffix)
			if index != tt.expected {
				t.Errorf("expected %q, got %q", tt.expected, index)
			}
		})
	}
}

func TestIsValidIndexSegment(t *testing.T) {
	for _, c := range invalidIndexSegmentChars {
		val := "team" + string(c) + "a"
		if isValidIndexSegment(val, false) {
			t.Errorf("expected %q to be rejected", val)
		}
	}
	for _, c := range invalidIndexStartChars {
		val := string(c) + "team"
		if isValidIndexSegment(val, true) {
			t.Errorf("expected %q to be rejected at the start of the index name", val)
		}
		if !isValidIndexSegment(val, false) {
			t.Errorf("expected %q to be accepted after the start of the index name", val)
		}
	}

	tests := []struct {
		val     string
		atStart bool
		valid   bool
	}{
		{val: "team-a", atStart: true, valid: true},
		{val: "team.a", atStart: true, valid: true},
		{val: "1.0.0", atStart: true, valid: true},
		{val: "équipe", atStart: true, valid: true},
		{val: "", atStart: false, valid: false},
		{val: ".team", atStart: false, valid: false},
		{val: "team..a", atStart: false, valid: false},
		{val: "Team", atStart: false, valid: false},
		{val: "ÉQUIPE", atStart: false, valid: false},
		{val: strings.Repeat("é", 128), atStart: false, valid: false},
		{val: strings.Repeat("é", 127), atStart: false, valid: true},
	}
	for _, tt := range tests {
		if got := isValidIndexSegment(tt.val, tt.atStart); got != tt.valid {
			t.Errorf("isValidIndexSegment(%q, %t) = %t, want %t", tt.val, tt.atStart, got, tt.valid)
		}
	}
}

func TestIndexResolver_LogsSkippedValues(t *testing.T) {
	core, logs := observer.New(zapcore.DebugLevel)
	resolver := newIndexResolver("ss4o_logs", "default", "namespace", zap.New(core))

	itemMap := pcommon.NewMap()
	itemMap.PutStr("tenant", "<item>")
	index := resolver.resolveIndexName("%{tenant}", "fallback", itemMap, []string{"tenant"},
		map[string]string{"tenant": "Scope"}, map[string]string{"tenant": "resource-tenant"}, "")
	assert.Equal(t, "resource-tenant", index)

	entries := logs.All()
	if assert.Len(t, entries, 2) {
		for i, want := range []map[string]any{
			{"key": "tenant", "value": "<item>", "level": "item"},
			{"key": "tenant", "value": "Scope", "level": "scope"},
		} {
			assert.Equal(t, zapcore.DebugLevel, entries[i].Level)
			assert.Equal(t, want, entries[i].ContextMap())
		}
	}
}
