// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build integration

package opensearchexporter

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/config/configoptional"
	"go.opentelemetry.io/collector/exporter/exporterhelper"
	"go.opentelemetry.io/collector/exporter/exportertest"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/ptrace"

	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/opensearchexporter/internal/metadata"
)

type dynamicIndexCase struct {
	name          string
	pattern       string
	timeFormat    string
	noFallback    bool
	scopeName     string
	resourceAttrs map[string]string
	scopeAttrs    map[string]string
	itemAttrs     map[string]string
	// expected is the concrete index OpenSearch must hold the document in.
	expected string
}

// dateToken stands for the UTC date in expected index names. It is replaced at
// assertion time because OpenSearch evaluates `{now/d}` when each document is
// indexed, which may fall on either side of midnight UTC.
const dateToken = "{date}"

// dynamicIndexCases returns the cases for one signal. fb is the configured fallback.
func dynamicIndexCases(signal, fb string) []dynamicIndexCase {
	return []dynamicIndexCase{
		{
			name:          "valid value is substituted",
			pattern:       "%{tenant}",
			resourceAttrs: map[string]string{"tenant": "team-a-" + signal},
			expected:      "team-a-" + signal,
		},
		{
			name:          "valid value in date math pattern is substituted",
			pattern:       "<%{tenant}-{now/d}>",
			resourceAttrs: map[string]string{"tenant": "team-b-" + signal},
			expected:      "team-b-" + signal + "-" + dateToken,
		},
		{
			name:          "angle-bracketed value falls back",
			pattern:       "%{tenant}",
			resourceAttrs: map[string]string{"tenant": "<.probe-whole-" + signal + ">"},
			expected:      fb,
		},
		{
			name:          "angle brackets split over placeholders fall back",
			pattern:       "%{tenant}-%{env}",
			resourceAttrs: map[string]string{"tenant": "<.probe-split-" + signal, "env": "prod>"},
			expected:      fb + "-" + fb,
		},
		{
			name:          "escaped dot in date math pattern falls back",
			pattern:       "<%{tenant}-{now/d}>",
			resourceAttrs: map[string]string{"tenant": `\.probe-escape-` + signal},
			expected:      fb + "-" + dateToken,
		},
		{
			name:          "braces in date math pattern fall back",
			pattern:       "<%{tenant}-{now/d}>",
			resourceAttrs: map[string]string{"tenant": "{now{'.probe-format-" + signal + "'}}"},
			expected:      fb + "-" + dateToken,
		},
		{
			name:          "leading dot falls back",
			pattern:       "%{tenant}",
			resourceAttrs: map[string]string{"tenant": ".probe-dot-" + signal},
			expected:      fb,
		},
		{
			name:          "leading underscore falls back",
			pattern:       "%{tenant}",
			resourceAttrs: map[string]string{"tenant": "_probe-" + signal},
			expected:      fb,
		},
		{
			name:          "uppercase falls back",
			pattern:       "otel-%{tenant}",
			resourceAttrs: map[string]string{"tenant": "Team-" + signal},
			expected:      "otel-" + fb,
		},
		{
			name:          "forbidden character falls back",
			pattern:       "otel-%{tenant}",
			resourceAttrs: map[string]string{"tenant": "team:" + signal},
			expected:      "otel-" + fb,
		},
		{
			name:          "invalid item value falls through to resource value",
			pattern:       "%{tenant}",
			resourceAttrs: map[string]string{"tenant": "team-c-" + signal},
			itemAttrs:     map[string]string{"tenant": "<.probe-item-" + signal + ">"},
			expected:      "team-c-" + signal,
		},
		{
			name:          "valid value with time suffix is substituted",
			pattern:       "%{tenant}",
			timeFormat:    "yyyy.MM.dd",
			resourceAttrs: map[string]string{"tenant": "team-d-" + signal},
			expected:      "team-d-" + signal + "-" + dateToken,
		},
		{
			name:          "invalid value with time suffix falls back",
			pattern:       "%{tenant}",
			timeFormat:    "yyyy.MM.dd",
			resourceAttrs: map[string]string{"tenant": "<.probe-suffix-" + signal + ">"},
			expected:      fb + "-" + dateToken,
		},
		{
			name:      "valid scope name is substituted",
			pattern:   "%{scope.name}",
			scopeName: "scope-" + signal,
			expected:  "scope-" + signal,
		},
		{
			name:      "invalid scope name falls back",
			pattern:   "%{scope.name}",
			scopeName: "<.probe-scope-" + signal + ">",
			expected:  fb,
		},
		{
			name:          "invalid scope attribute falls through to resource value",
			pattern:       "%{tenant}",
			scopeAttrs:    map[string]string{"tenant": "Probe-Scope-Attr"},
			resourceAttrs: map[string]string{"tenant": "team-e-" + signal},
			expected:      "team-e-" + signal,
		},
		{
			name:          "invalid value without fallback uses unknown",
			pattern:       "%{tenant}-" + signal,
			noFallback:    true,
			resourceAttrs: map[string]string{"tenant": "<.probe-unknown-" + signal + ">"},
			expected:      "unknown-" + signal,
		},
	}
}

func TestIntegration_DynamicIndex_InvalidValuesUseFallback(t *testing.T) {
	endpoint := setupOpenSearch(t)

	signals := []struct {
		name   string
		export func(t *testing.T, endpoint, pattern, fallback string, tc dynamicIndexCase)
	}{
		{name: "logs", export: exportDynamicIndexLogs},
		{name: "traces", export: exportDynamicIndexTraces},
		{name: "metrics", export: exportDynamicIndexMetrics},
	}

	for _, sig := range signals {
		for _, tc := range dynamicIndexCases(sig.name, "fallback-"+sig.name) {
			t.Run(sig.name+"/"+tc.name, func(t *testing.T) {
				fallback := "fallback-" + sig.name
				if tc.noFallback {
					fallback = ""
				}
				dayBefore := time.Now().UTC().Format("2006.01.02")
				before := countDocs(endpoint, strings.ReplaceAll(tc.expected, dateToken, dayBefore))
				sig.export(t, endpoint, tc.pattern, fallback, tc)
				dayAfter := time.Now().UTC().Format("2006.01.02")

				// The document lands in the index for the day it was indexed on.
				candidates := []string{strings.ReplaceAll(tc.expected, dateToken, dayBefore)}
				if dayAfter != dayBefore {
					candidates = append(candidates, strings.ReplaceAll(tc.expected, dateToken, dayAfter))
				}
				assert.Eventually(t, func() bool {
					total := 0
					for _, index := range candidates {
						total += countDocs(endpoint, index)
					}
					return total > before
				}, 15*time.Second, 500*time.Millisecond, "no document indexed into any of %q", candidates)
			})
		}
	}

	// Every rejected value above carries the "probe" marker, so no index named
	// after one may exist. OpenSearch plugins create their own dot-prefixed
	// indices in the background, so those are not checked.
	for index := range listIndices(t, endpoint) {
		assert.NotContains(t, index, "probe", "index %q was created from a rejected value", index)
	}
}

func newDynamicIndexConfig(endpoint string) *Config {
	cfg := NewFactory().CreateDefaultConfig().(*Config)
	cfg.ClientConfig.Endpoint = endpoint
	cfg.MappingsSettings.Mode = MappingOTelV1.String()
	cfg.QueueConfig = configoptional.None[exporterhelper.QueueBatchConfig]()
	return cfg
}

func startExporter(t *testing.T, start, shutdown func(context.Context) error) {
	t.Helper()
	require.NoError(t, start(t.Context()))
	t.Cleanup(func() {
		require.NoError(t, shutdown(context.Background())) //nolint:usetesting
	})
}

func setScope(scope pcommon.InstrumentationScope, tc dynamicIndexCase) {
	scope.SetName(tc.scopeName)
	putAttrs(scope.Attributes(), tc.scopeAttrs)
}

func putAttrs(m pcommon.Map, attrs map[string]string) {
	for k, v := range attrs {
		m.PutStr(k, v)
	}
}

func exportDynamicIndexLogs(t *testing.T, endpoint, pattern, fallback string, tc dynamicIndexCase) {
	cfg := newDynamicIndexConfig(endpoint)
	cfg.LogsIndex = pattern
	cfg.LogsIndexFallback = fallback
	cfg.LogsIndexTimeFormat = tc.timeFormat
	require.NoError(t, cfg.Validate())

	exp, err := NewFactory().CreateLogs(t.Context(), exportertest.NewNopSettings(metadata.Type), cfg)
	require.NoError(t, err)
	startExporter(t, func(ctx context.Context) error { return exp.Start(ctx, componenttest.NewNopHost()) }, exp.Shutdown)

	logs := plog.NewLogs()
	rl := logs.ResourceLogs().AppendEmpty()
	putAttrs(rl.Resource().Attributes(), tc.resourceAttrs)
	sl := rl.ScopeLogs().AppendEmpty()
	setScope(sl.Scope(), tc)
	lr := sl.LogRecords().AppendEmpty()
	putAttrs(lr.Attributes(), tc.itemAttrs)
	lr.Body().SetStr("dynamic index test")
	lr.SetTimestamp(pcommon.NewTimestampFromTime(time.Now()))
	require.NoError(t, exp.ConsumeLogs(t.Context(), logs))
}

func exportDynamicIndexTraces(t *testing.T, endpoint, pattern, fallback string, tc dynamicIndexCase) {
	cfg := newDynamicIndexConfig(endpoint)
	cfg.TracesIndex = pattern
	cfg.TracesIndexFallback = fallback
	cfg.TracesIndexTimeFormat = tc.timeFormat
	require.NoError(t, cfg.Validate())

	exp, err := NewFactory().CreateTraces(t.Context(), exportertest.NewNopSettings(metadata.Type), cfg)
	require.NoError(t, err)
	startExporter(t, func(ctx context.Context) error { return exp.Start(ctx, componenttest.NewNopHost()) }, exp.Shutdown)

	traces := ptrace.NewTraces()
	rs := traces.ResourceSpans().AppendEmpty()
	putAttrs(rs.Resource().Attributes(), tc.resourceAttrs)
	ss := rs.ScopeSpans().AppendEmpty()
	setScope(ss.Scope(), tc)
	span := ss.Spans().AppendEmpty()
	putAttrs(span.Attributes(), tc.itemAttrs)
	span.SetName("dynamic-index-test")
	span.SetTraceID(pcommon.TraceID{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16})
	span.SetSpanID(pcommon.SpanID{1, 2, 3, 4, 5, 6, 7, 8})
	now := time.Now()
	span.SetStartTimestamp(pcommon.NewTimestampFromTime(now.Add(-time.Second)))
	span.SetEndTimestamp(pcommon.NewTimestampFromTime(now))
	require.NoError(t, exp.ConsumeTraces(t.Context(), traces))
}

func exportDynamicIndexMetrics(t *testing.T, endpoint, pattern, fallback string, tc dynamicIndexCase) {
	cfg := newDynamicIndexConfig(endpoint)
	cfg.MetricsIndex = pattern
	cfg.MetricsIndexFallback = fallback
	cfg.MetricsIndexTimeFormat = tc.timeFormat
	require.NoError(t, cfg.Validate())

	exp, err := NewFactory().CreateMetrics(t.Context(), exportertest.NewNopSettings(metadata.Type), cfg)
	require.NoError(t, err)
	startExporter(t, func(ctx context.Context) error { return exp.Start(ctx, componenttest.NewNopHost()) }, exp.Shutdown)

	metrics := pmetric.NewMetrics()
	rm := metrics.ResourceMetrics().AppendEmpty()
	putAttrs(rm.Resource().Attributes(), tc.resourceAttrs)
	sm := rm.ScopeMetrics().AppendEmpty()
	setScope(sm.Scope(), tc)
	m := sm.Metrics().AppendEmpty()
	m.SetName("dynamic_index_test")
	dp := m.SetEmptyGauge().DataPoints().AppendEmpty()
	putAttrs(dp.Attributes(), tc.itemAttrs)
	dp.SetDoubleValue(1)
	dp.SetTimestamp(pcommon.NewTimestampFromTime(time.Now()))
	require.NoError(t, exp.ConsumeMetrics(t.Context(), metrics))
}

// countDocs returns the number of documents in index after a refresh, or 0 if
// the index does not exist or cannot be queried. It does not fail the test, so
// it is safe to poll from assert.Eventually.
func countDocs(endpoint, index string) int {
	if resp, err := http.Post(endpoint+"/"+index+"/_refresh", "application/json", http.NoBody); err == nil { //nolint:noctx // test-only, endpoint is a local container
		resp.Body.Close()
	}
	resp, err := http.Get(endpoint + "/" + index + "/_count") //nolint:noctx // test-only, endpoint is a local container
	if err != nil {
		return 0
	}
	defer resp.Body.Close()
	var body struct {
		Count int `json:"count"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&body) != nil {
		return 0
	}
	return body.Count
}

// listIndices returns the names of all indices, including hidden ones.
func listIndices(t *testing.T, endpoint string) map[string]struct{} {
	t.Helper()
	resp, err := http.Get(endpoint + "/_cat/indices?expand_wildcards=all&format=json&h=index") //nolint:noctx // test-only, endpoint is a local container
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)

	var rows []struct {
		Index string `json:"index"`
	}
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&rows))
	indices := make(map[string]struct{}, len(rows))
	for _, row := range rows {
		indices[row.Index] = struct{}{}
	}
	return indices
}
