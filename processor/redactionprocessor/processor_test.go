// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package redactionprocessor

import (
	"bytes"
	"context"
	"crypto/fips140"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/sha3"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/config/configopaque"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest"

	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/redactionprocessor/internal/db"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/redactionprocessor/internal/url"
)

type testConfig struct {
	allowed       map[string]pcommon.Value
	ignored       map[string]pcommon.Value
	redacted      map[string]pcommon.Value
	masked        map[string]pcommon.Value
	blockedKeys   map[string]pcommon.Value
	allowedValues map[string]pcommon.Value
	logBody       *pcommon.Value
	config        *Config
}

func newTestTelemetrySettings(tb testing.TB) component.TelemetrySettings {
	tb.Helper()

	settings := componenttest.NewNopTelemetrySettings()
	settings.Logger = zaptest.NewLogger(tb)
	return settings
}

// TestRedactUnknownAttributes validates that the processor deletes span
// attributes that are not the allowed keys list
func TestRedactUnknownAttributes(t *testing.T) {
	tc := testConfig{
		config: &Config{
			AllowedKeys: []string{"group", "id", "name"},
		},
		allowed: map[string]pcommon.Value{
			"group": pcommon.NewValueStr("temporary"),
			"id":    pcommon.NewValueInt(5),
			"name":  pcommon.NewValueStr("placeholder"),
		},
		ignored: map[string]pcommon.Value{
			"safe_attribute": pcommon.NewValueStr("4111111111111112"),
		},
		redacted: map[string]pcommon.Value{
			"credit_card": pcommon.NewValueStr("4111111111111111"),
		},
	}

	outTraces := runTest(t, tc)
	outLogs := runLogsTest(t, tc)
	outMetricsGauge := runMetricsTest(t, tc, pmetric.MetricTypeGauge)
	outMetricsSum := runMetricsTest(t, tc, pmetric.MetricTypeSum)
	outMetricsHistogram := runMetricsTest(t, tc, pmetric.MetricTypeHistogram)
	outMetricsExponentialHistogram := runMetricsTest(t, tc, pmetric.MetricTypeExponentialHistogram)
	outMetricsSummary := runMetricsTest(t, tc, pmetric.MetricTypeSummary)

	attrs := []pcommon.Map{
		outTraces.ResourceSpans().At(0).Resource().Attributes(),
		outTraces.ResourceSpans().At(0).ScopeSpans().At(0).Scope().Attributes(),
		outTraces.ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0).Attributes(),
		outLogs.ResourceLogs().At(0).Resource().Attributes(),
		outLogs.ResourceLogs().At(0).ScopeLogs().At(0).Scope().Attributes(),
		outLogs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Attributes(),
		outLogs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Body().Map(),
		outMetricsGauge.ResourceMetrics().At(0).Resource().Attributes(),
		outMetricsGauge.ResourceMetrics().At(0).ScopeMetrics().At(0).Scope().Attributes(),
		outMetricsGauge.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Gauge().DataPoints().At(0).Attributes(),
		outMetricsSum.ResourceMetrics().At(0).Resource().Attributes(),
		outMetricsSum.ResourceMetrics().At(0).ScopeMetrics().At(0).Scope().Attributes(),
		outMetricsSum.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Sum().DataPoints().At(0).Attributes(),
		outMetricsHistogram.ResourceMetrics().At(0).Resource().Attributes(),
		outMetricsHistogram.ResourceMetrics().At(0).ScopeMetrics().At(0).Scope().Attributes(),
		outMetricsHistogram.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Histogram().DataPoints().At(0).Attributes(),
		outMetricsExponentialHistogram.ResourceMetrics().At(0).Resource().Attributes(),
		outMetricsExponentialHistogram.ResourceMetrics().At(0).ScopeMetrics().At(0).Scope().Attributes(),
		outMetricsExponentialHistogram.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).ExponentialHistogram().DataPoints().At(0).Attributes(),
		outMetricsSummary.ResourceMetrics().At(0).Resource().Attributes(),
		outMetricsSummary.ResourceMetrics().At(0).ScopeMetrics().At(0).Scope().Attributes(),
		outMetricsSummary.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Summary().DataPoints().At(0).Attributes(),
	}
	for _, attr := range attrs {
		for k, v := range tc.allowed {
			val, ok := attr.Get(k)
			assert.True(t, ok)
			assert.Equal(t, v.AsRaw(), val.AsRaw())
		}
		for k := range tc.redacted {
			_, ok := attr.Get(k)
			assert.False(t, ok)
		}
	}
}

// TestAllowAllKeys validates that the processor does not delete
// span attributes that are not the allowed keys list if Config.AllowAllKeys
// is set to true
func TestAllowAllKeys(t *testing.T) {
	tc := testConfig{
		config: &Config{
			AllowedKeys:  []string{"group", "id"},
			AllowAllKeys: true,
		},
		allowed: map[string]pcommon.Value{
			"group": pcommon.NewValueStr("temporary"),
			"id":    pcommon.NewValueInt(5),
			"name":  pcommon.NewValueStr("placeholder"),
		},
	}

	outTraces := runTest(t, tc)
	outLogs := runLogsTest(t, tc)
	outMetricsGauge := runMetricsTest(t, tc, pmetric.MetricTypeGauge)
	outMetricsSum := runMetricsTest(t, tc, pmetric.MetricTypeSum)
	outMetricsHistogram := runMetricsTest(t, tc, pmetric.MetricTypeHistogram)
	outMetricsExponentialHistogram := runMetricsTest(t, tc, pmetric.MetricTypeExponentialHistogram)
	outMetricsSummary := runMetricsTest(t, tc, pmetric.MetricTypeSummary)

	attrs := []pcommon.Map{
		outTraces.ResourceSpans().At(0).Resource().Attributes(),
		outTraces.ResourceSpans().At(0).ScopeSpans().At(0).Scope().Attributes(),
		outTraces.ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0).Attributes(),
		outLogs.ResourceLogs().At(0).Resource().Attributes(),
		outLogs.ResourceLogs().At(0).ScopeLogs().At(0).Scope().Attributes(),
		outLogs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Attributes(),
		outLogs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Body().Map(),
		outMetricsGauge.ResourceMetrics().At(0).Resource().Attributes(),
		outMetricsGauge.ResourceMetrics().At(0).ScopeMetrics().At(0).Scope().Attributes(),
		outMetricsGauge.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Gauge().DataPoints().At(0).Attributes(),
		outMetricsSum.ResourceMetrics().At(0).Resource().Attributes(),
		outMetricsSum.ResourceMetrics().At(0).ScopeMetrics().At(0).Scope().Attributes(),
		outMetricsSum.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Sum().DataPoints().At(0).Attributes(),
		outMetricsHistogram.ResourceMetrics().At(0).Resource().Attributes(),
		outMetricsHistogram.ResourceMetrics().At(0).ScopeMetrics().At(0).Scope().Attributes(),
		outMetricsHistogram.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Histogram().DataPoints().At(0).Attributes(),
		outMetricsExponentialHistogram.ResourceMetrics().At(0).Resource().Attributes(),
		outMetricsExponentialHistogram.ResourceMetrics().At(0).ScopeMetrics().At(0).Scope().Attributes(),
		outMetricsExponentialHistogram.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).ExponentialHistogram().DataPoints().At(0).Attributes(),
		outMetricsSummary.ResourceMetrics().At(0).Resource().Attributes(),
		outMetricsSummary.ResourceMetrics().At(0).ScopeMetrics().At(0).Scope().Attributes(),
		outMetricsSummary.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Summary().DataPoints().At(0).Attributes(),
	}

	for _, attr := range attrs {
		for k, v := range tc.allowed {
			val, ok := attr.Get(k)
			assert.True(t, ok)
			assert.Equal(t, v.AsRaw(), val.AsRaw())
		}
		value, _ := attr.Get("name")
		assert.Equal(t, "placeholder", value.Str())
	}
}

// TestAllowAllKeysMaskValues validates that the processor still redacts
// span attribute values if Config.AllowAllKeys is set to true
func TestAllowAllKeysMaskValues(t *testing.T) {
	tc := testConfig{
		config: &Config{
			AllowedKeys:   []string{"group", "id", "name"},
			BlockedValues: []string{"4[0-9]{12}(?:[0-9]{3})?"},
			AllowAllKeys:  true,
		},
		allowed: map[string]pcommon.Value{
			"group": pcommon.NewValueStr("temporary"),
			"id":    pcommon.NewValueInt(5),
			"name":  pcommon.NewValueStr("placeholder"),
		},
		masked: map[string]pcommon.Value{
			"credit_card": pcommon.NewValueStr("placeholder 4111111111111111"),
		},
		allowedValues: map[string]pcommon.Value{
			"email": pcommon.NewValueStr("user@mycompany.com"),
		},
	}

	outTraces := runTest(t, tc)
	outLogs := runLogsTest(t, tc)
	outMetricsGauge := runMetricsTest(t, tc, pmetric.MetricTypeGauge)
	outMetricsSum := runMetricsTest(t, tc, pmetric.MetricTypeSum)
	outMetricsHistogram := runMetricsTest(t, tc, pmetric.MetricTypeHistogram)
	outMetricsExponentialHistogram := runMetricsTest(t, tc, pmetric.MetricTypeExponentialHistogram)
	outMetricsSummary := runMetricsTest(t, tc, pmetric.MetricTypeSummary)

	attrs := []pcommon.Map{
		outTraces.ResourceSpans().At(0).Resource().Attributes(),
		outTraces.ResourceSpans().At(0).ScopeSpans().At(0).Scope().Attributes(),
		outTraces.ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0).Attributes(),
		outLogs.ResourceLogs().At(0).Resource().Attributes(),
		outLogs.ResourceLogs().At(0).ScopeLogs().At(0).Scope().Attributes(),
		outLogs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Attributes(),
		outLogs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Body().Map(),
		outMetricsGauge.ResourceMetrics().At(0).Resource().Attributes(),
		outMetricsGauge.ResourceMetrics().At(0).ScopeMetrics().At(0).Scope().Attributes(),
		outMetricsGauge.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Gauge().DataPoints().At(0).Attributes(),
		outMetricsSum.ResourceMetrics().At(0).Resource().Attributes(),
		outMetricsSum.ResourceMetrics().At(0).ScopeMetrics().At(0).Scope().Attributes(),
		outMetricsSum.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Sum().DataPoints().At(0).Attributes(),
		outMetricsHistogram.ResourceMetrics().At(0).Resource().Attributes(),
		outMetricsHistogram.ResourceMetrics().At(0).ScopeMetrics().At(0).Scope().Attributes(),
		outMetricsHistogram.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Histogram().DataPoints().At(0).Attributes(),
		outMetricsExponentialHistogram.ResourceMetrics().At(0).Resource().Attributes(),
		outMetricsExponentialHistogram.ResourceMetrics().At(0).ScopeMetrics().At(0).Scope().Attributes(),
		outMetricsExponentialHistogram.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).ExponentialHistogram().DataPoints().At(0).Attributes(),
		outMetricsSummary.ResourceMetrics().At(0).Resource().Attributes(),
		outMetricsSummary.ResourceMetrics().At(0).ScopeMetrics().At(0).Scope().Attributes(),
		outMetricsSummary.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Summary().DataPoints().At(0).Attributes(),
	}

	for _, attr := range attrs {
		for k, v := range tc.allowed {
			val, ok := attr.Get(k)
			assert.True(t, ok)
			assert.Equal(t, v.AsRaw(), val.AsRaw())
		}
		value, _ := attr.Get("credit_card")
		assert.Equal(t, "placeholder ****", value.Str())

		value, _ = attr.Get("email")
		assert.Equal(t, "user@mycompany.com", value.Str())
	}
}

// TODO: Test redaction with metric tags in a metrics PR

// TestRedactSummaryDebug validates that the processor writes a verbose summary
// of any attributes it deleted to the new redaction.redacted.keys and
// redaction.redacted.count span attributes while set to full debug output
func TestRedactSummaryDebug(t *testing.T) {
	tc := testConfig{
		config: &Config{
			AllowedKeys:        []string{"id", "group", "name", "group.id", "member (id)", "token_some", "api_key_some", "email"},
			BlockedValues:      []string{"4[0-9]{12}(?:[0-9]{3})?"},
			IgnoredKeys:        []string{"safe_attribute"},
			IgnoredKeyPatterns: []string{"safeRE_attribute.*"},
			BlockedKeyPatterns: []string{".*(token|api_key).*"},
			AllowedValues:      []string{".+@mycompany.com"},
			Summary:            "debug",
		},
		allowed: map[string]pcommon.Value{
			"id":          pcommon.NewValueInt(5),
			"group.id":    pcommon.NewValueStr("some.valid.id"),
			"member (id)": pcommon.NewValueStr("some other valid id"),
		},
		masked: map[string]pcommon.Value{
			"name": pcommon.NewValueStr("placeholder 4111111111111111"),
		},
		ignored: map[string]pcommon.Value{
			"safe_attribute":          pcommon.NewValueStr("harmless 4111111111111112"),
			"safeRE_attribute_id":     pcommon.NewValueStr("safe id"),
			"safeRE_attribute_source": pcommon.NewValueStr("safe source"),
		},
		redacted: map[string]pcommon.Value{
			"credit_card": pcommon.NewValueStr("4111111111111111"),
		},
		blockedKeys: map[string]pcommon.Value{
			"token_some":   pcommon.NewValueStr("tokenize"),
			"api_key_some": pcommon.NewValueStr("apinize"),
		},
		allowedValues: map[string]pcommon.Value{
			"email": pcommon.NewValueStr("user@mycompany.com"),
		},
	}

	outTraces := runTest(t, tc)
	outLogs := runLogsTest(t, tc)
	outMetricsGauge := runMetricsTest(t, tc, pmetric.MetricTypeGauge)
	outMetricsSum := runMetricsTest(t, tc, pmetric.MetricTypeSum)
	outMetricsHistogram := runMetricsTest(t, tc, pmetric.MetricTypeHistogram)
	outMetricsExponentialHistogram := runMetricsTest(t, tc, pmetric.MetricTypeExponentialHistogram)
	outMetricsSummary := runMetricsTest(t, tc, pmetric.MetricTypeSummary)
	outLogBody := getLogBodyWithDebugAttrs(outLogs)

	attrs := []pcommon.Map{
		outTraces.ResourceSpans().At(0).Resource().Attributes(),
		outTraces.ResourceSpans().At(0).ScopeSpans().At(0).Scope().Attributes(),
		outTraces.ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0).Attributes(),
		outLogs.ResourceLogs().At(0).Resource().Attributes(),
		outLogs.ResourceLogs().At(0).ScopeLogs().At(0).Scope().Attributes(),
		outLogs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Attributes(),
		outLogBody,
		outMetricsGauge.ResourceMetrics().At(0).Resource().Attributes(),
		outMetricsGauge.ResourceMetrics().At(0).ScopeMetrics().At(0).Scope().Attributes(),
		outMetricsGauge.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Gauge().DataPoints().At(0).Attributes(),
		outMetricsSum.ResourceMetrics().At(0).Resource().Attributes(),
		outMetricsSum.ResourceMetrics().At(0).ScopeMetrics().At(0).Scope().Attributes(),
		outMetricsSum.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Sum().DataPoints().At(0).Attributes(),
		outMetricsHistogram.ResourceMetrics().At(0).Resource().Attributes(),
		outMetricsHistogram.ResourceMetrics().At(0).ScopeMetrics().At(0).Scope().Attributes(),
		outMetricsHistogram.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Histogram().DataPoints().At(0).Attributes(),
		outMetricsExponentialHistogram.ResourceMetrics().At(0).Resource().Attributes(),
		outMetricsExponentialHistogram.ResourceMetrics().At(0).ScopeMetrics().At(0).Scope().Attributes(),
		outMetricsExponentialHistogram.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).ExponentialHistogram().DataPoints().At(0).Attributes(),
		outMetricsSummary.ResourceMetrics().At(0).Resource().Attributes(),
		outMetricsSummary.ResourceMetrics().At(0).ScopeMetrics().At(0).Scope().Attributes(),
		outMetricsSummary.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Summary().DataPoints().At(0).Attributes(),
	}

	for _, attr := range attrs {
		deleted := make([]string, 0, len(tc.redacted))
		for k := range tc.redacted {
			_, ok := attr.Get(k)
			assert.False(t, ok)
			deleted = append(deleted, k)
		}
		redactedKeys, ok := attr.Get(redactionRedactedKeys)
		assert.True(t, ok)
		sort.Strings(deleted)
		assert.Equal(t, strings.Join(deleted, ","), redactedKeys.Str())
		redactedKeyCount, ok := attr.Get(redactionRedactedCount)
		assert.True(t, ok)
		assert.Equal(t, int64(len(deleted)), redactedKeyCount.Int())

		ignoredKeyCount, ok := attr.Get(redactionIgnoredCount)
		assert.True(t, ok)
		assert.Equal(t, int64(len(tc.ignored)), ignoredKeyCount.Int())

		blockedKeys := []string{"api_key_some", "name", "token_some"}
		maskedKeys, ok := attr.Get(redactionMaskedKeys)
		assert.True(t, ok)
		assert.Equal(t, strings.Join(blockedKeys, ","), maskedKeys.Str())
		maskedKeyCount, ok := attr.Get(redactionMaskedCount)
		assert.True(t, ok)
		assert.Equal(t, int64(3), maskedKeyCount.Int())
		value, _ := attr.Get("name")
		assert.Equal(t, "placeholder ****", value.Str())

		allowedValueCount, ok := attr.Get(redactionAllowedCount)
		assert.True(t, ok)
		assert.Equal(t, int64(1), allowedValueCount.Int())
		value, _ = attr.Get("email")
		assert.Equal(t, "user@mycompany.com", value.Str())

		value, _ = attr.Get("api_key_some")
		assert.Equal(t, "****", value.Str())
		value, _ = attr.Get("token_some")
		assert.Equal(t, "****", value.Str())
	}
}

func getLogBodyWithDebugAttrs(outLogs plog.Logs) pcommon.Map {
	outLogBody := outLogs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Body().Map()
	outLogAttr := outLogs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Attributes()

	bodyRedactedKeys, ok := outLogAttr.Get(redactionBodyRedactedKeys)
	if ok {
		outLogBody.PutStr(redactionRedactedKeys, bodyRedactedKeys.Str())
	}
	bodyRedactedCount, ok := outLogAttr.Get(redactionBodyRedactedCount)
	if ok {
		outLogBody.PutInt(redactionRedactedCount, bodyRedactedCount.Int())
	}
	bodyMaskedKeys, ok := outLogAttr.Get(redactionBodyMaskedKeys)
	if ok {
		outLogBody.PutStr(redactionMaskedKeys, bodyMaskedKeys.Str())
	}
	bodyMaskedCount, ok := outLogAttr.Get(redactionBodyMaskedCount)
	if ok {
		outLogBody.PutInt(redactionMaskedCount, bodyMaskedCount.Int())
	}
	bodyAllowedKeys, ok := outLogAttr.Get(redactionBodyAllowedKeys)
	if ok {
		outLogBody.PutStr(redactionAllowedKeys, bodyAllowedKeys.Str())
	}
	bodyAllowedCount, ok := outLogAttr.Get(redactionBodyAllowedCount)
	if ok {
		outLogBody.PutInt(redactionAllowedCount, bodyAllowedCount.Int())
	}
	bodyIgnoredCount, ok := outLogAttr.Get(redactionBodyIgnoredCount)
	if ok {
		outLogBody.PutInt(redactionIgnoredCount, bodyIgnoredCount.Int())
	}
	return outLogBody
}

func TestRedactSummaryDebugHashHMACSHA256(t *testing.T) {
	tc := testConfig{
		config: &Config{
			AllowedKeys:        []string{"id", "group", "name", "group.id", "member (id)", "token_some", "api_key_some", "email"},
			BlockedValues:      []string{"4[0-9]{12}(?:[0-9]{3})?"},
			HashFunction:       HMACSHA256,
			HMACKey:            configopaque.String("test-secret-key-32-bytes-long"),
			IgnoredKeys:        []string{"safe_attribute"},
			IgnoredKeyPatterns: []string{"safeRE_attribute.*"},
			BlockedKeyPatterns: []string{".*token.*", ".*api_key.*"},
			Summary:            "debug",
		},
		allowed: map[string]pcommon.Value{
			"id":          pcommon.NewValueInt(5),
			"group.id":    pcommon.NewValueStr("some.valid.id"),
			"member (id)": pcommon.NewValueStr("some other valid id"),
		},
		masked: map[string]pcommon.Value{
			"name": pcommon.NewValueStr("placeholder 4111111111111111"),
		},
		ignored: map[string]pcommon.Value{
			"safe_attribute":          pcommon.NewValueStr("harmless 4111111111111112"),
			"safeRE_attribute_id":     pcommon.NewValueStr("safe id"),
			"safeRE_attribute_source": pcommon.NewValueStr("safe source"),
		},
		redacted: map[string]pcommon.Value{
			"credit_card": pcommon.NewValueStr("4111111111111111"),
		},
		blockedKeys: map[string]pcommon.Value{
			"token_some":   pcommon.NewValueStr("tokenize"),
			"api_key_some": pcommon.NewValueStr("apinize"),
		},
		allowedValues: map[string]pcommon.Value{
			"email": pcommon.NewValueStr("user@mycompany.com"),
		},
	}

	outTraces := runTest(t, tc)
	outLogs := runLogsTest(t, tc)
	outMetricsGauge := runMetricsTest(t, tc, pmetric.MetricTypeGauge)
	outMetricsSum := runMetricsTest(t, tc, pmetric.MetricTypeSum)
	outMetricsHistogram := runMetricsTest(t, tc, pmetric.MetricTypeHistogram)
	outMetricsExponentialHistogram := runMetricsTest(t, tc, pmetric.MetricTypeExponentialHistogram)
	outMetricsSummary := runMetricsTest(t, tc, pmetric.MetricTypeSummary)
	outLogBody := getLogBodyWithDebugAttrs(outLogs)

	attrs := []pcommon.Map{
		outTraces.ResourceSpans().At(0).Resource().Attributes(),
		outTraces.ResourceSpans().At(0).ScopeSpans().At(0).Scope().Attributes(),
		outTraces.ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0).Attributes(),
		outLogs.ResourceLogs().At(0).Resource().Attributes(),
		outLogs.ResourceLogs().At(0).ScopeLogs().At(0).Scope().Attributes(),
		outLogs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Attributes(),
		outLogBody,
		outMetricsGauge.ResourceMetrics().At(0).Resource().Attributes(),
		outMetricsGauge.ResourceMetrics().At(0).ScopeMetrics().At(0).Scope().Attributes(),
		outMetricsGauge.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Gauge().DataPoints().At(0).Attributes(),
		outMetricsSum.ResourceMetrics().At(0).Resource().Attributes(),
		outMetricsSum.ResourceMetrics().At(0).ScopeMetrics().At(0).Scope().Attributes(),
		outMetricsSum.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Sum().DataPoints().At(0).Attributes(),
		outMetricsHistogram.ResourceMetrics().At(0).Resource().Attributes(),
		outMetricsHistogram.ResourceMetrics().At(0).ScopeMetrics().At(0).Scope().Attributes(),
		outMetricsHistogram.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Histogram().DataPoints().At(0).Attributes(),
		outMetricsExponentialHistogram.ResourceMetrics().At(0).Resource().Attributes(),
		outMetricsExponentialHistogram.ResourceMetrics().At(0).ScopeMetrics().At(0).Scope().Attributes(),
		outMetricsExponentialHistogram.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).ExponentialHistogram().DataPoints().At(0).Attributes(),
		outMetricsSummary.ResourceMetrics().At(0).Resource().Attributes(),
		outMetricsSummary.ResourceMetrics().At(0).ScopeMetrics().At(0).Scope().Attributes(),
		outMetricsSummary.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Summary().DataPoints().At(0).Attributes(),
	}

	for _, attr := range attrs {
		deleted := make([]string, 0, len(tc.redacted))
		for k := range tc.redacted {
			_, ok := attr.Get(k)
			assert.False(t, ok)
			deleted = append(deleted, k)
		}
		redactedKeys, ok := attr.Get(redactionRedactedKeys)
		assert.True(t, ok)
		sort.Strings(deleted)
		assert.Equal(t, strings.Join(deleted, ","), redactedKeys.Str())
		maskedKeyCount, ok := attr.Get(redactionRedactedCount)
		assert.True(t, ok)
		assert.Equal(t, int64(len(deleted)), maskedKeyCount.Int())

		ignoredKeyCount, ok := attr.Get(redactionIgnoredCount)
		assert.True(t, ok)
		assert.Equal(t, int64(len(tc.ignored)), ignoredKeyCount.Int())

		blockedKeys := []string{"api_key_some", "name", "token_some"}
		maskedKeys, ok := attr.Get(redactionMaskedKeys)
		assert.True(t, ok)
		assert.Equal(t, strings.Join(blockedKeys, ","), maskedKeys.Str())
		maskedValueCount, ok := attr.Get(redactionMaskedCount)
		assert.True(t, ok)
		assert.Equal(t, int64(3), maskedValueCount.Int())

		// Verify HMAC-SHA256 produces consistent but different output than plain text
		value, _ := attr.Get("name")
		hashedValue := value.Str()
		assert.NotEqual(t, "placeholder ****", hashedValue)
		assert.NotEqual(t, "placeholder 4111111111111111", hashedValue)
		assert.Contains(t, hashedValue, "placeholder ")
		assert.Len(t, strings.TrimPrefix(hashedValue, "placeholder "), 64) // SHA256 hex = 64 chars

		value, _ = attr.Get("api_key_some")
		assert.Len(t, value.Str(), 64)
		value, _ = attr.Get("token_some")
		assert.Len(t, value.Str(), 64)
	}
}

func TestRedactSummaryDebugHashHMACSHA512(t *testing.T) {
	tc := testConfig{
		config: &Config{
			AllowedKeys:   []string{"id", "group", "name"},
			BlockedValues: []string{"(?:[0-9]{1,3}\\.){3}[0-9]{1,3}"}, // IPv4 regex
			HashFunction:  HMACSHA512,
			HMACKey:       configopaque.String("test-secret-key-for-hmac-sha512"),
			Summary:       "debug",
		},
		allowed: map[string]pcommon.Value{
			"id": pcommon.NewValueInt(5),
		},
		masked: map[string]pcommon.Value{
			"name": pcommon.NewValueStr("User from 192.168.1.100"),
		},
	}

	outTraces := runTest(t, tc)
	attr := outTraces.ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0).Attributes()

	value, _ := attr.Get("name")
	hashedValue := value.Str()
	// Verify HMAC-SHA512 produces consistent output
	assert.Contains(t, hashedValue, "User from ")
	// SHA512 hex output = 128 characters
	ipPart := strings.TrimPrefix(hashedValue, "User from ")
	assert.Len(t, ipPart, 128)
	assert.NotEqual(t, "192.168.1.100", ipPart)
}

func TestHMACConsistency(t *testing.T) {
	// Test that same input + same key produces same output
	config := &Config{
		AllowedKeys:   []string{"ip_address"},
		BlockedValues: []string{"(?:[0-9]{1,3}\\.){3}[0-9]{1,3}"},
		HashFunction:  HMACSHA256,
		HMACKey:       configopaque.String("consistent-key-test"),
		Summary:       "silent",
	}

	testIP := "192.168.1.100"

	// First run
	tc1 := testConfig{
		config: config,
		masked: map[string]pcommon.Value{
			"ip_address": pcommon.NewValueStr(testIP),
		},
	}
	out1 := runTest(t, tc1)
	attr1 := out1.ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0).Attributes()
	value1, _ := attr1.Get("ip_address")

	// Second run with same config
	tc2 := testConfig{
		config: config,
		masked: map[string]pcommon.Value{
			"ip_address": pcommon.NewValueStr(testIP),
		},
	}
	out2 := runTest(t, tc2)
	attr2 := out2.ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0).Attributes()
	value2, _ := attr2.Get("ip_address")

	// Verify consistency
	assert.Equal(t, value1.Str(), value2.Str(), "Same IP with same key should produce same HMAC")
	assert.NotEqual(t, testIP, value1.Str(), "HMAC output should not match original IP")
}

func TestHMACDifferentKeys(t *testing.T) {
	// Test that same input + different keys produce different outputs
	testIP := "10.0.0.1"

	config1 := &Config{
		AllowedKeys:   []string{"ip_address"},
		BlockedValues: []string{"(?:[0-9]{1,3}\\.){3}[0-9]{1,3}"},
		HashFunction:  HMACSHA256,
		HMACKey:       configopaque.String("key-one-aaaaaaaaaaaaaaaaaaaaaaaa"), // 32 bytes, the minimum Validate accepts
		Summary:       "silent",
	}

	config2 := &Config{
		AllowedKeys:   []string{"ip_address"},
		BlockedValues: []string{"(?:[0-9]{1,3}\\.){3}[0-9]{1,3}"},
		HashFunction:  HMACSHA256,
		HMACKey:       configopaque.String("key-two-bbbbbbbbbbbbbbbbbbbbbbbb"), // 32 bytes, the minimum Validate accepts
		Summary:       "silent",
	}

	tc1 := testConfig{
		config: config1,
		masked: map[string]pcommon.Value{
			"ip_address": pcommon.NewValueStr(testIP),
		},
	}
	out1 := runTest(t, tc1)
	attr1 := out1.ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0).Attributes()
	value1, _ := attr1.Get("ip_address")

	tc2 := testConfig{
		config: config2,
		masked: map[string]pcommon.Value{
			"ip_address": pcommon.NewValueStr(testIP),
		},
	}
	out2 := runTest(t, tc2)
	attr2 := out2.ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0).Attributes()
	value2, _ := attr2.Get("ip_address")

	// Verify different keys produce different outputs
	assert.NotEqual(t, value1.Str(), value2.Str(), "Same IP with different keys should produce different HMACs")
	assert.NotEqual(t, testIP, value1.Str())
	assert.NotEqual(t, testIP, value2.Str())
}

func TestRedactSummaryDebugHashMD5(t *testing.T) {
	if fips140.Enabled() {
		t.Skip("md5 is rejected by Config.Validate in FIPS 140-3 mode and panics under GODEBUG=fips140=only")
	}
	tc := testConfig{
		config: &Config{
			AllowedKeys:        []string{"id", "group", "name", "group.id", "member (id)", "token_some", "api_key_some", "email"},
			BlockedValues:      []string{"4[0-9]{12}(?:[0-9]{3})?"},
			HashFunction:       MD5,
			IgnoredKeys:        []string{"safe_attribute"},
			IgnoredKeyPatterns: []string{"safeRE_attribute.*"},
			BlockedKeyPatterns: []string{".*token.*", ".*api_key.*"},
			Summary:            "debug",
		},
		allowed: map[string]pcommon.Value{
			"id":          pcommon.NewValueInt(5),
			"group.id":    pcommon.NewValueStr("some.valid.id"),
			"member (id)": pcommon.NewValueStr("some other valid id"),
		},
		masked: map[string]pcommon.Value{
			"name": pcommon.NewValueStr("placeholder 4111111111111111"),
		},
		ignored: map[string]pcommon.Value{
			"safe_attribute":          pcommon.NewValueStr("harmless 4111111111111112"),
			"safeRE_attribute_id":     pcommon.NewValueStr("safe id"),
			"safeRE_attribute_source": pcommon.NewValueStr("safe source"),
		},
		redacted: map[string]pcommon.Value{
			"credit_card": pcommon.NewValueStr("4111111111111111"),
		},
		blockedKeys: map[string]pcommon.Value{
			"token_some":   pcommon.NewValueStr("tokenize"),
			"api_key_some": pcommon.NewValueStr("apinize"),
		},
		allowedValues: map[string]pcommon.Value{
			"email": pcommon.NewValueStr("user@mycompany.com"),
		},
	}

	outTraces := runTest(t, tc)
	outLogs := runLogsTest(t, tc)
	outMetricsGauge := runMetricsTest(t, tc, pmetric.MetricTypeGauge)
	outMetricsSum := runMetricsTest(t, tc, pmetric.MetricTypeSum)
	outMetricsHistogram := runMetricsTest(t, tc, pmetric.MetricTypeHistogram)
	outMetricsExponentialHistogram := runMetricsTest(t, tc, pmetric.MetricTypeExponentialHistogram)
	outMetricsSummary := runMetricsTest(t, tc, pmetric.MetricTypeSummary)
	outLogBody := getLogBodyWithDebugAttrs(outLogs)

	attrs := []pcommon.Map{
		outTraces.ResourceSpans().At(0).Resource().Attributes(),
		outTraces.ResourceSpans().At(0).ScopeSpans().At(0).Scope().Attributes(),
		outTraces.ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0).Attributes(),
		outLogs.ResourceLogs().At(0).Resource().Attributes(),
		outLogs.ResourceLogs().At(0).ScopeLogs().At(0).Scope().Attributes(),
		outLogs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Attributes(),
		outLogBody,
		outMetricsGauge.ResourceMetrics().At(0).Resource().Attributes(),
		outMetricsGauge.ResourceMetrics().At(0).ScopeMetrics().At(0).Scope().Attributes(),
		outMetricsGauge.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Gauge().DataPoints().At(0).Attributes(),
		outMetricsSum.ResourceMetrics().At(0).Resource().Attributes(),
		outMetricsSum.ResourceMetrics().At(0).ScopeMetrics().At(0).Scope().Attributes(),
		outMetricsSum.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Sum().DataPoints().At(0).Attributes(),
		outMetricsHistogram.ResourceMetrics().At(0).Resource().Attributes(),
		outMetricsHistogram.ResourceMetrics().At(0).ScopeMetrics().At(0).Scope().Attributes(),
		outMetricsHistogram.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Histogram().DataPoints().At(0).Attributes(),
		outMetricsExponentialHistogram.ResourceMetrics().At(0).Resource().Attributes(),
		outMetricsExponentialHistogram.ResourceMetrics().At(0).ScopeMetrics().At(0).Scope().Attributes(),
		outMetricsExponentialHistogram.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).ExponentialHistogram().DataPoints().At(0).Attributes(),
		outMetricsSummary.ResourceMetrics().At(0).Resource().Attributes(),
		outMetricsSummary.ResourceMetrics().At(0).ScopeMetrics().At(0).Scope().Attributes(),
		outMetricsSummary.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Summary().DataPoints().At(0).Attributes(),
	}

	for _, attr := range attrs {
		deleted := make([]string, 0, len(tc.redacted))
		for k := range tc.redacted {
			_, ok := attr.Get(k)
			assert.False(t, ok)
			deleted = append(deleted, k)
		}
		redactedKeys, ok := attr.Get(redactionRedactedKeys)
		assert.True(t, ok)
		sort.Strings(deleted)
		assert.Equal(t, strings.Join(deleted, ","), redactedKeys.Str())
		maskedKeyCount, ok := attr.Get(redactionRedactedCount)
		assert.True(t, ok)
		assert.Equal(t, int64(len(deleted)), maskedKeyCount.Int())

		ignoredKeyCount, ok := attr.Get(redactionIgnoredCount)
		assert.True(t, ok)
		assert.Equal(t, int64(len(tc.ignored)), ignoredKeyCount.Int())

		blockedKeys := []string{"api_key_some", "name", "token_some"}
		maskedKeys, ok := attr.Get(redactionMaskedKeys)
		assert.True(t, ok)
		assert.Equal(t, strings.Join(blockedKeys, ","), maskedKeys.Str())
		maskedValueCount, ok := attr.Get(redactionMaskedCount)
		assert.True(t, ok)
		assert.Equal(t, int64(3), maskedValueCount.Int())
		value, _ := attr.Get("name")
		assert.Equal(t, "placeholder 5910f4ea0062a0e29afd3dccc741e3ce", value.Str())
		value, _ = attr.Get("api_key_some")
		assert.Equal(t, "93a699237950bde9eb9d25c7ead025f3", value.Str())
		value, _ = attr.Get("token_some")
		assert.Equal(t, "77e9ef3680c5518785ef0121d3884c3d", value.Str())
	}
}

// TestRedactSummaryInfo validates that the processor writes a verbose summary
// of any attributes it deleted to the new redaction.redacted.count span
// attribute (but not to redaction.redacted.keys) when set to the info level
// of output
func TestRedactSummaryInfo(t *testing.T) {
	tc := testConfig{
		config: &Config{
			AllowedKeys:        []string{"id", "name", "group", "email"},
			BlockedValues:      []string{"4[0-9]{12}(?:[0-9]{3})?"},
			IgnoredKeys:        []string{"safe_attribute"},
			IgnoredKeyPatterns: []string{"safeRE_attribute.*"},
			AllowedValues:      []string{".+@mycompany.com"},
			Summary:            "info",
		},
		allowed: map[string]pcommon.Value{
			"id": pcommon.NewValueInt(5),
		},
		ignored: map[string]pcommon.Value{
			"safe_attribute":          pcommon.NewValueStr("harmless but suspicious 4111111111111141"),
			"safeRE_attribute_id":     pcommon.NewValueStr("safe id"),
			"safeRE_attribute_source": pcommon.NewValueStr("safe source"),
		},
		masked: map[string]pcommon.Value{
			"name": pcommon.NewValueStr("placeholder 4111111111111111"),
		},
		redacted: map[string]pcommon.Value{
			"credit_card": pcommon.NewValueStr("4111111111111111"),
		},
		allowedValues: map[string]pcommon.Value{
			"email": pcommon.NewValueStr("user@mycompany.com"),
		},
	}

	outTraces := runTest(t, tc)
	outLogs := runLogsTest(t, tc)
	outMetricsGauge := runMetricsTest(t, tc, pmetric.MetricTypeGauge)
	outMetricsSum := runMetricsTest(t, tc, pmetric.MetricTypeSum)
	outMetricsHistogram := runMetricsTest(t, tc, pmetric.MetricTypeHistogram)
	outMetricsExponentialHistogram := runMetricsTest(t, tc, pmetric.MetricTypeExponentialHistogram)
	outMetricsSummary := runMetricsTest(t, tc, pmetric.MetricTypeSummary)
	outLogBody := getLogBodyWithDebugAttrs(outLogs)

	attrs := []pcommon.Map{
		outTraces.ResourceSpans().At(0).Resource().Attributes(),
		outTraces.ResourceSpans().At(0).ScopeSpans().At(0).Scope().Attributes(),
		outTraces.ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0).Attributes(),
		outLogs.ResourceLogs().At(0).Resource().Attributes(),
		outLogs.ResourceLogs().At(0).ScopeLogs().At(0).Scope().Attributes(),
		outLogs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Attributes(),
		outLogBody,
		outMetricsGauge.ResourceMetrics().At(0).Resource().Attributes(),
		outMetricsGauge.ResourceMetrics().At(0).ScopeMetrics().At(0).Scope().Attributes(),
		outMetricsGauge.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Gauge().DataPoints().At(0).Attributes(),
		outMetricsSum.ResourceMetrics().At(0).Resource().Attributes(),
		outMetricsSum.ResourceMetrics().At(0).ScopeMetrics().At(0).Scope().Attributes(),
		outMetricsSum.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Sum().DataPoints().At(0).Attributes(),
		outMetricsHistogram.ResourceMetrics().At(0).Resource().Attributes(),
		outMetricsHistogram.ResourceMetrics().At(0).ScopeMetrics().At(0).Scope().Attributes(),
		outMetricsHistogram.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Histogram().DataPoints().At(0).Attributes(),
		outMetricsExponentialHistogram.ResourceMetrics().At(0).Resource().Attributes(),
		outMetricsExponentialHistogram.ResourceMetrics().At(0).ScopeMetrics().At(0).Scope().Attributes(),
		outMetricsExponentialHistogram.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).ExponentialHistogram().DataPoints().At(0).Attributes(),
		outMetricsSummary.ResourceMetrics().At(0).Resource().Attributes(),
		outMetricsSummary.ResourceMetrics().At(0).ScopeMetrics().At(0).Scope().Attributes(),
		outMetricsSummary.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Summary().DataPoints().At(0).Attributes(),
	}

	for _, attr := range attrs {
		deleted := make([]string, 0, len(tc.redacted))
		for k := range tc.redacted {
			_, ok := attr.Get(k)
			assert.False(t, ok)
			deleted = append(deleted, k)
		}
		_, ok := attr.Get(redactionRedactedKeys)
		assert.False(t, ok)
		maskedKeyCount, ok := attr.Get(redactionRedactedCount)
		assert.True(t, ok)
		assert.Equal(t, int64(len(deleted)), maskedKeyCount.Int())
		_, ok = attr.Get(redactionMaskedKeys)
		assert.False(t, ok)

		maskedValueCount, ok := attr.Get(redactionMaskedCount)
		assert.True(t, ok)
		assert.Equal(t, int64(1), maskedValueCount.Int())
		value, _ := attr.Get("name")
		assert.Equal(t, "placeholder ****", value.Str())

		allowedValueCount, ok := attr.Get(redactionAllowedCount)
		assert.True(t, ok)
		assert.Equal(t, int64(1), allowedValueCount.Int())
		value, _ = attr.Get("email")
		assert.Equal(t, "user@mycompany.com", value.Str())

		ignoredKeyCount, ok := attr.Get(redactionIgnoredCount)
		assert.True(t, ok)
		assert.Equal(t, int64(3), ignoredKeyCount.Int())
		value, _ = attr.Get("safe_attribute")
		assert.Equal(t, "harmless but suspicious 4111111111111141", value.Str())
		value, _ = attr.Get("safeRE_attribute_id")
		assert.Equal(t, "safe id", value.Str())
		value, _ = attr.Get("safeRE_attribute_source")
		assert.Equal(t, "safe source", value.Str())
	}
}

// TestRedactSummarySilent validates that the processor does not create the
// summary attributes when set to silent
func TestRedactSummarySilent(t *testing.T) {
	tc := testConfig{
		config: &Config{
			AllowedKeys:   []string{"id", "name", "group"},
			BlockedValues: []string{"4[0-9]{12}(?:[0-9]{3})?"},
			Summary:       "silent",
		},
		allowed: map[string]pcommon.Value{
			"id": pcommon.NewValueInt(5),
		},
		masked: map[string]pcommon.Value{
			"name": pcommon.NewValueStr("placeholder 4111111111111111"),
		},
		redacted: map[string]pcommon.Value{
			"credit_card": pcommon.NewValueStr("4111111111111111"),
		},
	}

	outTraces := runTest(t, tc)
	outLogs := runLogsTest(t, tc)
	outMetricsGauge := runMetricsTest(t, tc, pmetric.MetricTypeGauge)
	outMetricsSum := runMetricsTest(t, tc, pmetric.MetricTypeSum)
	outMetricsHistogram := runMetricsTest(t, tc, pmetric.MetricTypeHistogram)
	outMetricsExponentialHistogram := runMetricsTest(t, tc, pmetric.MetricTypeExponentialHistogram)
	outMetricsSummary := runMetricsTest(t, tc, pmetric.MetricTypeSummary)
	outLogBody := getLogBodyWithDebugAttrs(outLogs)

	attrs := []pcommon.Map{
		outTraces.ResourceSpans().At(0).Resource().Attributes(),
		outTraces.ResourceSpans().At(0).ScopeSpans().At(0).Scope().Attributes(),
		outTraces.ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0).Attributes(),
		outLogs.ResourceLogs().At(0).Resource().Attributes(),
		outLogs.ResourceLogs().At(0).ScopeLogs().At(0).Scope().Attributes(),
		outLogs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Attributes(),
		outLogBody,
		outMetricsGauge.ResourceMetrics().At(0).Resource().Attributes(),
		outMetricsGauge.ResourceMetrics().At(0).ScopeMetrics().At(0).Scope().Attributes(),
		outMetricsGauge.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Gauge().DataPoints().At(0).Attributes(),
		outMetricsSum.ResourceMetrics().At(0).Resource().Attributes(),
		outMetricsSum.ResourceMetrics().At(0).ScopeMetrics().At(0).Scope().Attributes(),
		outMetricsSum.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Sum().DataPoints().At(0).Attributes(),
		outMetricsHistogram.ResourceMetrics().At(0).Resource().Attributes(),
		outMetricsHistogram.ResourceMetrics().At(0).ScopeMetrics().At(0).Scope().Attributes(),
		outMetricsHistogram.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Histogram().DataPoints().At(0).Attributes(),
		outMetricsExponentialHistogram.ResourceMetrics().At(0).Resource().Attributes(),
		outMetricsExponentialHistogram.ResourceMetrics().At(0).ScopeMetrics().At(0).Scope().Attributes(),
		outMetricsExponentialHistogram.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).ExponentialHistogram().DataPoints().At(0).Attributes(),
		outMetricsSummary.ResourceMetrics().At(0).Resource().Attributes(),
		outMetricsSummary.ResourceMetrics().At(0).ScopeMetrics().At(0).Scope().Attributes(),
		outMetricsSummary.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Summary().DataPoints().At(0).Attributes(),
	}

	for _, attr := range attrs {
		for k := range tc.redacted {
			_, ok := attr.Get(k)
			assert.False(t, ok)
		}
		_, ok := attr.Get(redactionRedactedKeys)
		assert.False(t, ok)
		_, ok = attr.Get(redactionRedactedCount)
		assert.False(t, ok)
		_, ok = attr.Get(redactionMaskedKeys)
		assert.False(t, ok)
		_, ok = attr.Get(redactionMaskedCount)
		assert.False(t, ok)
		value, _ := attr.Get("name")
		assert.Equal(t, "placeholder ****", value.Str())
	}
}

// TestRedactSummaryDefault validates that the processor does not create the
// summary attributes by default
func TestRedactSummaryDefault(t *testing.T) {
	tc := testConfig{
		config: &Config{AllowedKeys: []string{"id", "name", "group"}},
		allowed: map[string]pcommon.Value{
			"id": pcommon.NewValueInt(5),
		},
		ignored: map[string]pcommon.Value{
			"internal": pcommon.NewValueStr("a harmless 12 digits 4111111111111113"),
		},
		masked: map[string]pcommon.Value{
			"name": pcommon.NewValueStr("placeholder 4111111111111111"),
		},
	}

	outTraces := runTest(t, tc)
	outLogs := runLogsTest(t, tc)
	outMetricsGauge := runMetricsTest(t, tc, pmetric.MetricTypeGauge)
	outMetricsSum := runMetricsTest(t, tc, pmetric.MetricTypeSum)
	outMetricsHistogram := runMetricsTest(t, tc, pmetric.MetricTypeHistogram)
	outMetricsExponentialHistogram := runMetricsTest(t, tc, pmetric.MetricTypeExponentialHistogram)
	outMetricsSummary := runMetricsTest(t, tc, pmetric.MetricTypeSummary)
	outLogBody := getLogBodyWithDebugAttrs(outLogs)

	attrs := []pcommon.Map{
		outTraces.ResourceSpans().At(0).Resource().Attributes(),
		outTraces.ResourceSpans().At(0).ScopeSpans().At(0).Scope().Attributes(),
		outTraces.ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0).Attributes(),
		outLogs.ResourceLogs().At(0).Resource().Attributes(),
		outLogs.ResourceLogs().At(0).ScopeLogs().At(0).Scope().Attributes(),
		outLogs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Attributes(),
		outLogBody,
		outMetricsGauge.ResourceMetrics().At(0).Resource().Attributes(),
		outMetricsGauge.ResourceMetrics().At(0).ScopeMetrics().At(0).Scope().Attributes(),
		outMetricsGauge.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Gauge().DataPoints().At(0).Attributes(),
		outMetricsSum.ResourceMetrics().At(0).Resource().Attributes(),
		outMetricsSum.ResourceMetrics().At(0).ScopeMetrics().At(0).Scope().Attributes(),
		outMetricsSum.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Sum().DataPoints().At(0).Attributes(),
		outMetricsHistogram.ResourceMetrics().At(0).Resource().Attributes(),
		outMetricsHistogram.ResourceMetrics().At(0).ScopeMetrics().At(0).Scope().Attributes(),
		outMetricsHistogram.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Histogram().DataPoints().At(0).Attributes(),
		outMetricsExponentialHistogram.ResourceMetrics().At(0).Resource().Attributes(),
		outMetricsExponentialHistogram.ResourceMetrics().At(0).ScopeMetrics().At(0).Scope().Attributes(),
		outMetricsExponentialHistogram.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).ExponentialHistogram().DataPoints().At(0).Attributes(),
		outMetricsSummary.ResourceMetrics().At(0).Resource().Attributes(),
		outMetricsSummary.ResourceMetrics().At(0).ScopeMetrics().At(0).Scope().Attributes(),
		outMetricsSummary.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Summary().DataPoints().At(0).Attributes(),
	}

	for _, attr := range attrs {
		_, ok := attr.Get(redactionRedactedKeys)
		assert.False(t, ok)
		_, ok = attr.Get(redactionRedactedCount)
		assert.False(t, ok)
		_, ok = attr.Get(redactionMaskedKeys)
		assert.False(t, ok)
		_, ok = attr.Get(redactionMaskedCount)
		assert.False(t, ok)
		_, ok = attr.Get(redactionIgnoredCount)
		assert.False(t, ok)
	}
}

// TestMultipleBlockValues validates that the processor can block multiple
// patterns
func TestMultipleBlockValues(t *testing.T) {
	tc := testConfig{
		config: &Config{
			AllowedKeys:   []string{"id", "name", "mystery"},
			BlockedValues: []string{"4[0-9]{12}(?:[0-9]{3})?", "(5[1-5][0-9]{3})"},
			Summary:       "debug",
		},
		allowed: map[string]pcommon.Value{
			"id":      pcommon.NewValueInt(5),
			"mystery": pcommon.NewValueStr("mystery 52000"),
		},
		masked: map[string]pcommon.Value{
			"name": pcommon.NewValueStr("placeholder 4111111111111111 52000"),
		},
		redacted: map[string]pcommon.Value{
			"credit_card": pcommon.NewValueStr("4111111111111111"),
		},
	}

	outTraces := runTest(t, tc)
	outLogs := runLogsTest(t, tc)
	outMetricsGauge := runMetricsTest(t, tc, pmetric.MetricTypeGauge)
	outMetricsSum := runMetricsTest(t, tc, pmetric.MetricTypeSum)
	outMetricsHistogram := runMetricsTest(t, tc, pmetric.MetricTypeHistogram)
	outMetricsExponentialHistogram := runMetricsTest(t, tc, pmetric.MetricTypeExponentialHistogram)
	outMetricsSummary := runMetricsTest(t, tc, pmetric.MetricTypeSummary)
	outLogBody := getLogBodyWithDebugAttrs(outLogs)

	attrs := []pcommon.Map{
		outTraces.ResourceSpans().At(0).Resource().Attributes(),
		outTraces.ResourceSpans().At(0).ScopeSpans().At(0).Scope().Attributes(),
		outTraces.ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0).Attributes(),
		outLogs.ResourceLogs().At(0).Resource().Attributes(),
		outLogs.ResourceLogs().At(0).ScopeLogs().At(0).Scope().Attributes(),
		outLogs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Attributes(),
		outLogBody,
		outMetricsGauge.ResourceMetrics().At(0).Resource().Attributes(),
		outMetricsGauge.ResourceMetrics().At(0).ScopeMetrics().At(0).Scope().Attributes(),
		outMetricsGauge.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Gauge().DataPoints().At(0).Attributes(),
		outMetricsSum.ResourceMetrics().At(0).Resource().Attributes(),
		outMetricsSum.ResourceMetrics().At(0).ScopeMetrics().At(0).Scope().Attributes(),
		outMetricsSum.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Sum().DataPoints().At(0).Attributes(),
		outMetricsHistogram.ResourceMetrics().At(0).Resource().Attributes(),
		outMetricsHistogram.ResourceMetrics().At(0).ScopeMetrics().At(0).Scope().Attributes(),
		outMetricsHistogram.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Histogram().DataPoints().At(0).Attributes(),
		outMetricsExponentialHistogram.ResourceMetrics().At(0).Resource().Attributes(),
		outMetricsExponentialHistogram.ResourceMetrics().At(0).ScopeMetrics().At(0).Scope().Attributes(),
		outMetricsExponentialHistogram.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).ExponentialHistogram().DataPoints().At(0).Attributes(),
		outMetricsSummary.ResourceMetrics().At(0).Resource().Attributes(),
		outMetricsSummary.ResourceMetrics().At(0).ScopeMetrics().At(0).Scope().Attributes(),
		outMetricsSummary.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Summary().DataPoints().At(0).Attributes(),
	}

	for _, attr := range attrs {
		deleted := make([]string, 0, len(tc.redacted))
		for k := range tc.redacted {
			_, ok := attr.Get(k)
			assert.False(t, ok)
			deleted = append(deleted, k)
		}
		redactedKeys, ok := attr.Get(redactionRedactedKeys)
		assert.True(t, ok)
		assert.Equal(t, strings.Join(deleted, ","), redactedKeys.Str())
		redactedKeyCount, ok := attr.Get(redactionRedactedCount)
		assert.True(t, ok)
		assert.Equal(t, int64(len(deleted)), redactedKeyCount.Int())

		blockedKeys := []string{"name", "mystery"}
		maskedValues, ok := attr.Get(redactionMaskedKeys)
		assert.True(t, ok)
		sort.Strings(blockedKeys)
		assert.Equal(t, strings.Join(blockedKeys, ","), maskedValues.Str())
		assert.Equal(t, pcommon.ValueTypeStr, maskedValues.Type())
		assert.Equal(t, strings.Join(blockedKeys, ","), maskedValues.Str())
		maskedKeyCount, ok := attr.Get(redactionMaskedCount)
		assert.True(t, ok)
		assert.Equal(t, int64(len(blockedKeys)), maskedKeyCount.Int())
		nameValue, _ := attr.Get("name")
		mysteryValue, _ := attr.Get("mystery")
		assert.Equal(t, "placeholder **** ****", nameValue.Str())
		assert.Equal(t, "mystery ****", mysteryValue.Str())
	}
}

// TestBlockedValuesAppliedInConfigOrder validates that blocked_values patterns
// are applied in the order they are listed in the configuration. When two
// patterns match overlapping regions of the same value, the outcome depends on
// the application order, so the order must be deterministic and follow the
// configuration.
func TestBlockedValuesAppliedInConfigOrder(t *testing.T) {
	emailPattern := `[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}`
	postalCodePattern := `\b\d{3}-\d{4}\b`
	// The local part of this email address also matches the postal code
	// pattern, so the two patterns overlap on this value.
	input := "777-7777@example.com"

	testCases := []struct {
		name          string
		blockedValues []string
		expected      string
	}{
		{
			name:          "email pattern first masks the whole address",
			blockedValues: []string{emailPattern, postalCodePattern},
			expected:      "****",
		},
		{
			name:          "postal code pattern first masks only the local part",
			blockedValues: []string{postalCodePattern, emailPattern},
			expected:      "****@example.com",
		},
	}

	for _, tt := range testCases {
		t.Run(tt.name, func(t *testing.T) {
			// Repeat to make a regression to nondeterministic ordering fail
			// reliably instead of intermittently.
			for range 10 {
				config := &Config{
					AllowAllKeys:  true,
					BlockedValues: tt.blockedValues,
				}
				processor, err := newRedaction(t.Context(), config, newTestTelemetrySettings(t))
				require.NoError(t, err)

				attrs := pcommon.NewMap()
				attrs.PutStr("email", input)
				processor.processAttrs(t.Context(), attrs)
				val, found := attrs.Get("email")
				require.True(t, found)
				assert.Equal(t, tt.expected, val.Str())

				body := pcommon.NewValueStr(input)
				processor.processLogBody(t.Context(), body, pcommon.NewMap())
				assert.Equal(t, tt.expected, body.Str())
			}
		})
	}
}

// TestProcessAttrsAppliedTwice validates a use case when data is coming through redaction processor more than once.
// Existing attributes must be updated, not overridden or ignored.
func TestProcessAttrsAppliedTwice(t *testing.T) {
	config := &Config{
		AllowedKeys:   []string{"id", "credit_card", "mystery"},
		BlockedValues: []string{"4[0-9]{12}(?:[0-9]{3})?"},
		Summary:       "debug",
	}
	processor, err := newRedaction(t.Context(), config, newTestTelemetrySettings(t))
	require.NoError(t, err)

	attrs := pcommon.NewMap()
	assert.NoError(t, attrs.FromRaw(map[string]any{
		"id":                   5,
		"redundant":            1.2,
		"mystery":              "mystery ****",
		"credit_card":          "4111111111111111",
		redactionRedactedKeys:  "dropped_attr1,dropped_attr2",
		redactionRedactedCount: 2,
		redactionMaskedKeys:    "mystery",
		redactionMaskedCount:   1,
	}))
	processor.processAttrs(t.Context(), attrs)

	assert.Equal(t, 7, attrs.Len())
	val, found := attrs.Get(redactionRedactedKeys)
	assert.True(t, found)
	assert.Equal(t, "dropped_attr1,dropped_attr2,redundant", val.Str())
	val, found = attrs.Get(redactionRedactedCount)
	assert.True(t, found)
	assert.Equal(t, int64(3), val.Int())
	val, found = attrs.Get(redactionMaskedCount)
	assert.True(t, found)
	assert.Equal(t, int64(2), val.Int())
}

// TestSummaryAcrossChainedProcessors validates how each outcome behaves when
// data passes through more than one redaction processor. Redacting a key and
// masking a value are events a later pass cannot observe again, so they add up
// across the chain. Allowing and ignoring a key describe the record as it now
// stands, and every pass re-derives those in full, so the later pass replaces
// what it finds instead of counting the same attribute twice.
// https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/50770
func TestSummaryAcrossChainedProcessors(t *testing.T) {
	t.Run("re-derived outcomes do not double", func(t *testing.T) {
		for _, summary := range []string{debug, info} {
			t.Run(summary, func(t *testing.T) {
				config := &Config{
					AllowedKeys:   []string{"email", "id"},
					IgnoredKeys:   []string{"trace_id"},
					AllowedValues: []string{`.+@mycompany\.com`},
					Summary:       summary,
				}
				attrs := pcommon.NewMap()
				attrs.PutStr("email", "someone@mycompany.com")
				attrs.PutStr("id", "5")
				attrs.PutStr("trace_id", "abc")
				attrs.PutStr("unknown", "dropped")

				// Three processors with the identical configuration, as a
				// chained pipeline would apply them.
				for pass := 1; pass <= 3; pass++ {
					processor, err := newRedaction(t.Context(), config, newTestTelemetrySettings(t))
					require.NoError(t, err)
					processor.processAttrs(t.Context(), attrs)
				}

				// One attribute was allowed and one ignored, however many
				// processors looked at them.
				value, found := attrs.Get(redactionAllowedCount)
				require.True(t, found)
				assert.Equal(t, int64(1), value.Int(), "the same allowed attribute was counted once per pass")
				value, found = attrs.Get(redactionIgnoredCount)
				require.True(t, found)
				assert.Equal(t, int64(1), value.Int(), "the same ignored attribute was counted once per pass")

				if summary == debug {
					value, found = attrs.Get(redactionAllowedKeys)
					require.True(t, found)
					assert.Equal(t, "email", value.Str(), "the same allowed attribute was listed once per pass")
				}
			})
		}
	})

	t.Run("completed work accumulates", func(t *testing.T) {
		attrs := pcommon.NewMap()
		attrs.PutStr("keep", "1")
		attrs.PutStr("first", "2")
		attrs.PutStr("second", "3")

		// Each processor redacts a different key, so the summary describes
		// both by the time the data leaves the chain.
		for _, allowed := range [][]string{{"keep", "first"}, {"keep"}} {
			processor, err := newRedaction(t.Context(), &Config{AllowedKeys: allowed, Summary: debug}, newTestTelemetrySettings(t))
			require.NoError(t, err)
			processor.processAttrs(t.Context(), attrs)
		}

		value, found := attrs.Get(redactionRedactedKeys)
		require.True(t, found)
		assert.Equal(t, "first,second", value.Str())
		value, found = attrs.Get(redactionRedactedCount)
		require.True(t, found)
		assert.Equal(t, int64(2), value.Int())
	})

	t.Run("a pass that re-derives nothing clears the upstream value", func(t *testing.T) {
		attrs := pcommon.NewMap()
		attrs.PutStr("email", "someone@mycompany.com")

		upstream, err := newRedaction(t.Context(), &Config{
			AllowedKeys:   []string{"email"},
			AllowedValues: []string{`.+@mycompany\.com`},
			Summary:       debug,
		}, newTestTelemetrySettings(t))
		require.NoError(t, err)
		upstream.processAttrs(t.Context(), attrs)
		_, found := attrs.Get(redactionAllowedKeys)
		require.True(t, found, "the upstream processor allowed nothing to report on")

		// The same attribute, but this processor has no allowed_values, so it
		// allows nothing. The upstream summary no longer describes the record.
		downstream, err := newRedaction(t.Context(), &Config{
			AllowedKeys: []string{"email"},
			Summary:     debug,
		}, newTestTelemetrySettings(t))
		require.NoError(t, err)
		downstream.processAttrs(t.Context(), attrs)

		_, found = attrs.Get(redactionAllowedKeys)
		assert.False(t, found, "a stale allowed key list survived a pass that allowed nothing")
		_, found = attrs.Get(redactionAllowedCount)
		assert.False(t, found, "a stale allowed count survived a pass that allowed nothing")
	})
}

// summaryAttrPrefix is the prefix every attribute the processor writes about
// its own work shares. The tests discover the summary attributes through it
// rather than listing them, so an attribute added to the processor later is
// covered without the tests needing to be updated.
const summaryAttrPrefix = "redaction."

// reentryRecord builds a log record that produces every outcome the processor
// reports on -- redacted, masked, allowed and ignored -- in the attributes and
// in the log body, and returns the logs along with the record inside them.
func reentryRecord() (plog.Logs, plog.LogRecord) {
	logs := plog.NewLogs()
	record := logs.ResourceLogs().AppendEmpty().ScopeLogs().AppendEmpty().LogRecords().AppendEmpty()

	attrs := record.Attributes()
	attrs.PutStr("id", "5")
	attrs.PutStr("mail", "someone@mycompany.com")
	attrs.PutStr("card", "4111111111111111")
	attrs.PutStr("unknown", "dropped")
	attrs.PutStr("ignored", "untouched")

	body := record.Body().SetEmptyMap()
	body.PutStr("body_mail", "someone@mycompany.com")
	body.PutStr("body_card", "4111111111111111")
	body.PutStr("body_unknown", "dropped")
	body.PutStr("ignored", "untouched")

	return logs, record
}

// reentryConfig is the configuration reentryRecord is written against.
func reentryConfig() *Config {
	return &Config{
		AllowedKeys:   []string{"id", "mail", "card", "body_mail", "body_card"},
		IgnoredKeys:   []string{"ignored"},
		AllowedValues: []string{`.+@mycompany\.com`},
		BlockedValues: []string{"4[0-9]{12}(?:[0-9]{3})?"},
		Summary:       debug,
	}
}

// collectSummaryAttrs returns a detached copy of every attribute the processor
// wrote about its own work.
func collectSummaryAttrs(attrs pcommon.Map) pcommon.Map {
	found := pcommon.NewMap()
	for key, value := range attrs.All() {
		if strings.HasPrefix(key, summaryAttrPrefix) {
			value.CopyTo(found.PutEmpty(key))
		}
	}
	return found
}

// TestDiagnosticAttrsSurviveReentry validates that the summary attributes the
// processor writes pass through a second redaction processor as the processor's
// own bookkeeping, rather than being deleted, masked or counted as user data.
//
// Each case adds a rule that reaches a summary attribute only on the second
// pass, so it corrupts the summary if the processor does not exempt its own
// attributes.
// https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/50770
func TestDiagnosticAttrsSurviveReentry(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*Config)
	}{
		{"no rule reaches the summary", func(*Config) {}},
		{"blocked key patterns match the summary keys", func(c *Config) {
			c.BlockedKeyPatterns = []string{`.*\.keys$`, `.*\.count$`}
		}},
		{"blocked values match the summary values", func(c *Config) {
			c.BlockedValues = append(c.BlockedValues, "unknown")
		}},
		{"allowed values match the summary values", func(c *Config) {
			c.AllowedValues = append(c.AllowedValues, "^unknown$", "^body_unknown$")
		}},
		{"redact all types exposes the summary counts", func(c *Config) {
			c.RedactAllTypes = true
			c.BlockedKeyPatterns = []string{`.*\.count$`}
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			config := reentryConfig()
			tt.mutate(config)
			processor, err := newRedaction(t.Context(), config, newTestTelemetrySettings(t))
			require.NoError(t, err)

			logs, record := reentryRecord()
			_, err = processor.processLogs(t.Context(), logs)
			require.NoError(t, err)

			// The first pass must actually redact, otherwise the assertions
			// below hold trivially.
			_, found := record.Attributes().Get("unknown")
			require.False(t, found, "the unknown attribute was not redacted")
			_, found = record.Body().Map().Get("body_unknown")
			require.False(t, found, "the unknown log body key was not redacted")

			firstPass := collectSummaryAttrs(record.Attributes())

			// Guard against the fixture drifting so that an outcome, or one of
			// the two code paths that report outcomes, stops being exercised.
			for _, outcome := range []string{"redacted", "masked", "allowed", "ignored"} {
				var sawAttr, sawBody bool
				for key := range firstPass.All() {
					if !strings.Contains(key, outcome) {
						continue
					}
					if strings.HasPrefix(key, summaryAttrPrefix+"body.") {
						sawBody = true
					} else {
						sawAttr = true
					}
				}
				require.Truef(t, sawAttr, "the first pass reported no attribute %s outcome", outcome)
				require.Truef(t, sawBody, "the first pass reported no log body %s outcome", outcome)
			}

			// Send the same record through a second time, as a chained
			// pipeline would.
			_, err = processor.processLogs(t.Context(), logs)
			require.NoError(t, err)

			for key, before := range firstPass.All() {
				value, found := record.Attributes().Get(key)
				if !assert.Truef(t, found, "%s was deleted on re-entry", key) {
					continue
				}
				if strings.HasSuffix(key, ".count") {
					// A masked count is rewritten as a string, which makes the
					// running total read back as zero at the next hop.
					if !assert.Equalf(t, pcommon.ValueTypeInt, value.Type(),
						"%s was rewritten as a string on re-entry", key) {
						continue
					}
					assert.GreaterOrEqualf(t, value.Int(), before.Int(),
						"%s went backwards on re-entry", key)
					continue
				}
				// Masking replaces the whole value, so a merged list that still
				// carries every name it started with was left alone.
				names := strings.Split(value.Str(), attrValuesSeparator)
				for name := range strings.SplitSeq(before.Str(), attrValuesSeparator) {
					assert.Containsf(t, names, name, "%s lost %q on re-entry", key, name)
				}
			}

			// Nothing the processor wrote may be reported as user data.
			for key, value := range collectSummaryAttrs(record.Attributes()).All() {
				if !strings.HasSuffix(key, ".keys") {
					continue
				}
				for name := range strings.SplitSeq(value.Str(), attrValuesSeparator) {
					assert.Falsef(t, isSummaryAttr(name), "%s was reported as user data in %s", name, key)
				}
			}

			// With nothing left to redact, the redacted totals must not move.
			for _, key := range []string{redactionRedactedCount, redactionBodyRedactedCount} {
				before, found := firstPass.Get(key)
				require.Truef(t, found, "the first pass wrote no %s", key)
				after, found := record.Attributes().Get(key)
				require.Truef(t, found, "%s was deleted on re-entry", key)
				assert.Equalf(t, before.Int(), after.Int(),
					"the second pass redacted data it should have passed through, per %s", key)
			}
		})
	}
}

// TestDiagnosticAttrsStrippedWhenSilent validates that a processor whose
// summary is silent claims no ownership of an audit trail it finds: it emits
// no summary of its own, so the ordinary allow list decides what survives,
// which is what lets a strict egress processor strip an upstream trail.
func TestDiagnosticAttrsStrippedWhenSilent(t *testing.T) {
	tests := []struct {
		name string
		// egress is the configuration of the second processor. Its summary is
		// left unset throughout, which is silent by default.
		egress *Config
		// kept lists the summary attributes expected to survive it.
		kept []string
	}{
		{
			name:   "an allow list that omits them strips the trail",
			egress: &Config{AllowedKeys: []string{"id"}},
		},
		{
			name:   "allowing every key keeps the trail",
			egress: &Config{AllowedKeys: []string{"id"}, AllowAllKeys: true},
			kept:   nil, // filled in below with everything the first pass wrote
		},
		{
			name:   "an allow list that names one keeps only that one",
			egress: &Config{AllowedKeys: []string{"id", redactionRedactedCount}},
			kept:   []string{redactionRedactedCount},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			upstream, err := newRedaction(t.Context(), reentryConfig(), newTestTelemetrySettings(t))
			require.NoError(t, err)

			logs, record := reentryRecord()
			_, err = upstream.processLogs(t.Context(), logs)
			require.NoError(t, err)

			trail := collectSummaryAttrs(record.Attributes())
			require.NotEqual(t, 0, trail.Len(), "the upstream processor left no audit trail to strip")

			want := tt.kept
			if tt.egress.AllowAllKeys {
				// Nothing is redacted at all, so the whole trail is expected.
				for key := range trail.All() {
					want = append(want, key)
				}
			}

			egress, err := newRedaction(t.Context(), tt.egress, newTestTelemetrySettings(t))
			require.NoError(t, err)
			_, err = egress.processLogs(t.Context(), logs)
			require.NoError(t, err)

			survived := collectSummaryAttrs(record.Attributes())
			assert.Equal(t, len(want), survived.Len(),
				"unexpected number of summary attributes survived the egress processor")
			for _, key := range want {
				before, found := trail.Get(key)
				require.Truef(t, found, "the first pass wrote no %s", key)
				after, found := survived.Get(key)
				if !assert.Truef(t, found, "%s was stripped", key) {
					continue
				}
				assert.Equalf(t, before.AsRaw(), after.AsRaw(), "%s was modified by the egress processor", key)
			}

			_, found := record.Attributes().Get("id")
			assert.True(t, found, "the allowed attribute was stripped")
		})
	}
}

// TestSummaryAttrNamesInLogBodyAreUserData validates that a log body key that
// happens to be named after a summary attribute is redacted like any other
// unknown key. The processor only ever writes its summary to the record
// attributes, so such a key in a body carries user data and must not inherit
// the exemption that the attributes get.
func TestSummaryAttrNamesInLogBodyAreUserData(t *testing.T) {
	processor, err := newRedaction(t.Context(), &Config{AllowedKeys: []string{"id"}, Summary: debug}, newTestTelemetrySettings(t))
	require.NoError(t, err)

	logs := plog.NewLogs()
	record := logs.ResourceLogs().AppendEmpty().ScopeLogs().AppendEmpty().LogRecords().AppendEmpty()
	body := record.Body().SetEmptyMap()
	for key := range summaryAttrs {
		body.PutStr(key, "user data")
	}
	body.PutStr("id", "5")

	_, err = processor.processLogs(t.Context(), logs)
	require.NoError(t, err)

	for key := range summaryAttrs {
		_, found := record.Body().Map().Get(key)
		assert.Falsef(t, found, "the log body key %s was not redacted", key)
	}
	_, found := record.Body().Map().Get("id")
	assert.True(t, found, "the allowed log body key was redacted")

	// The record attributes carry the summary, and it describes the body keys
	// that were dropped rather than inheriting their names as its own.
	count, found := record.Attributes().Get(redactionBodyRedactedCount)
	require.True(t, found)
	assert.Equal(t, int64(len(summaryAttrs)), count.Int())
}

// TestRedactAllTypesFalse validates that not all types are redacted when the setting is false
func TestRedactAllTypesFalse(t *testing.T) {
	tc := testConfig{
		config: &Config{
			AllowedKeys:    []string{"group", "id", "name"},
			AllowAllKeys:   true,
			BlockedValues:  []string{"4[0-9]{12}(?:[0-9]{3})?"},
			RedactAllTypes: false,
		},
		allowed: map[string]pcommon.Value{
			"group":           pcommon.NewValueStr("temporary"),
			"id":              pcommon.NewValueInt(5),
			"name":            pcommon.NewValueStr("placeholder"),
			"credit_card_int": pcommon.NewValueInt(4111111111111111),
		},
		masked: map[string]pcommon.Value{
			"credit_card": pcommon.NewValueStr("placeholder 4111111111111111"),
		},
	}

	outTraces := runTest(t, tc)
	outLogs := runLogsTest(t, tc)
	outMetricsGauge := runMetricsTest(t, tc, pmetric.MetricTypeGauge)
	outMetricsSum := runMetricsTest(t, tc, pmetric.MetricTypeSum)
	outMetricsHistogram := runMetricsTest(t, tc, pmetric.MetricTypeHistogram)
	outMetricsExponentialHistogram := runMetricsTest(t, tc, pmetric.MetricTypeExponentialHistogram)
	outMetricsSummary := runMetricsTest(t, tc, pmetric.MetricTypeSummary)

	attrs := []pcommon.Map{
		outTraces.ResourceSpans().At(0).Resource().Attributes(),
		outTraces.ResourceSpans().At(0).ScopeSpans().At(0).Scope().Attributes(),
		outTraces.ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0).Attributes(),
		outLogs.ResourceLogs().At(0).Resource().Attributes(),
		outLogs.ResourceLogs().At(0).ScopeLogs().At(0).Scope().Attributes(),
		outLogs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Attributes(),
		outMetricsGauge.ResourceMetrics().At(0).Resource().Attributes(),
		outMetricsGauge.ResourceMetrics().At(0).ScopeMetrics().At(0).Scope().Attributes(),
		outMetricsGauge.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Gauge().DataPoints().At(0).Attributes(),
		outMetricsSum.ResourceMetrics().At(0).Resource().Attributes(),
		outMetricsSum.ResourceMetrics().At(0).ScopeMetrics().At(0).Scope().Attributes(),
		outMetricsSum.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Sum().DataPoints().At(0).Attributes(),
		outMetricsHistogram.ResourceMetrics().At(0).Resource().Attributes(),
		outMetricsHistogram.ResourceMetrics().At(0).ScopeMetrics().At(0).Scope().Attributes(),
		outMetricsHistogram.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Histogram().DataPoints().At(0).Attributes(),
		outMetricsExponentialHistogram.ResourceMetrics().At(0).Resource().Attributes(),
		outMetricsExponentialHistogram.ResourceMetrics().At(0).ScopeMetrics().At(0).Scope().Attributes(),
		outMetricsExponentialHistogram.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).ExponentialHistogram().DataPoints().At(0).Attributes(),
		outMetricsSummary.ResourceMetrics().At(0).Resource().Attributes(),
		outMetricsSummary.ResourceMetrics().At(0).ScopeMetrics().At(0).Scope().Attributes(),
		outMetricsSummary.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Summary().DataPoints().At(0).Attributes(),
	}

	for _, attr := range attrs {
		for k, v := range tc.allowed {
			val, ok := attr.Get(k)
			assert.True(t, ok)
			assert.Equal(t, v.AsRaw(), val.AsRaw())
		}
		value, _ := attr.Get("credit_card")
		assert.Equal(t, "placeholder ****", value.Str())
	}
}

// TestRedactAllTypesTrue validates the redact all types setting ensures ints and maps can be redacted
func TestRedactAllTypesTrue(t *testing.T) {
	tc := testConfig{
		config: &Config{
			AllowedKeys:    []string{"group", "id", "name"},
			AllowAllKeys:   true,
			BlockedValues:  []string{"4[0-9]{12}(?:[0-9]{3})?"},
			RedactAllTypes: true,
		},
		allowed: map[string]pcommon.Value{
			"group": pcommon.NewValueStr("temporary"),
			"id":    pcommon.NewValueInt(5),
			"name":  pcommon.NewValueStr("placeholder"),
		},
		masked: map[string]pcommon.Value{
			"credit_card":     pcommon.NewValueStr("placeholder 4111111111111111"),
			"credit_card_int": pcommon.NewValueInt(4111111111111111),
		},
	}

	outTraces := runTest(t, tc)
	outLogs := runLogsTest(t, tc)
	outMetricsGauge := runMetricsTest(t, tc, pmetric.MetricTypeGauge)
	outMetricsSum := runMetricsTest(t, tc, pmetric.MetricTypeSum)
	outMetricsHistogram := runMetricsTest(t, tc, pmetric.MetricTypeHistogram)
	outMetricsExponentialHistogram := runMetricsTest(t, tc, pmetric.MetricTypeExponentialHistogram)
	outMetricsSummary := runMetricsTest(t, tc, pmetric.MetricTypeSummary)

	attrs := []pcommon.Map{
		outTraces.ResourceSpans().At(0).Resource().Attributes(),
		outTraces.ResourceSpans().At(0).ScopeSpans().At(0).Scope().Attributes(),
		outTraces.ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0).Attributes(),
		outLogs.ResourceLogs().At(0).Resource().Attributes(),
		outLogs.ResourceLogs().At(0).ScopeLogs().At(0).Scope().Attributes(),
		outLogs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Attributes(),
		outMetricsGauge.ResourceMetrics().At(0).Resource().Attributes(),
		outMetricsGauge.ResourceMetrics().At(0).ScopeMetrics().At(0).Scope().Attributes(),
		outMetricsGauge.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Gauge().DataPoints().At(0).Attributes(),
		outMetricsSum.ResourceMetrics().At(0).Resource().Attributes(),
		outMetricsSum.ResourceMetrics().At(0).ScopeMetrics().At(0).Scope().Attributes(),
		outMetricsSum.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Sum().DataPoints().At(0).Attributes(),
		outMetricsHistogram.ResourceMetrics().At(0).Resource().Attributes(),
		outMetricsHistogram.ResourceMetrics().At(0).ScopeMetrics().At(0).Scope().Attributes(),
		outMetricsHistogram.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Histogram().DataPoints().At(0).Attributes(),
		outMetricsExponentialHistogram.ResourceMetrics().At(0).Resource().Attributes(),
		outMetricsExponentialHistogram.ResourceMetrics().At(0).ScopeMetrics().At(0).Scope().Attributes(),
		outMetricsExponentialHistogram.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).ExponentialHistogram().DataPoints().At(0).Attributes(),
		outMetricsSummary.ResourceMetrics().At(0).Resource().Attributes(),
		outMetricsSummary.ResourceMetrics().At(0).ScopeMetrics().At(0).Scope().Attributes(),
		outMetricsSummary.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Summary().DataPoints().At(0).Attributes(),
	}

	for _, attr := range attrs {
		for k, v := range tc.allowed {
			val, ok := attr.Get(k)
			assert.True(t, ok)
			assert.Equal(t, v.AsRaw(), val.AsRaw())
		}
		value, _ := attr.Get("credit_card")
		assert.Equal(t, "placeholder ****", value.Str())

		value, _ = attr.Get("credit_card_int")
		assert.Equal(t, "****", value.Str())
	}
}

func TestSpanEventRedacted(t *testing.T) {
	inBatch := ptrace.NewTraces()
	rs := inBatch.ResourceSpans().AppendEmpty()
	ils := rs.ScopeSpans().AppendEmpty()

	library := ils.Scope()
	library.SetName("first-library")
	span := ils.Spans().AppendEmpty()
	span.SetName("first-batch-first-span")
	span.SetTraceID([16]byte{1, 2, 3, 4})

	event := span.Events().AppendEmpty()
	event.SetName("event-one")

	event.Attributes().PutStr("password", "xyzxyz")
	event.Attributes().PutStr("username", "foobar")

	config := &Config{
		AllowAllKeys:  true,
		BlockedValues: []string{"xyzxyz"},
		Summary:       "debug",
	}
	processor, err := newRedaction(t.Context(), config, newTestTelemetrySettings(t))
	require.NoError(t, err)

	outTraces, err := processor.processTraces(t.Context(), inBatch)
	require.NoError(t, err)

	attr := outTraces.ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0).Events().At(0).Attributes()

	val, ok := attr.Get("password")
	require.True(t, ok)
	assert.Equal(t, "****", val.Str())

	val, ok = attr.Get("username")
	require.True(t, ok)
	require.Equal(t, "foobar", val.Str())
}

func TestLogBodyAllowedStringValue(t *testing.T) {
	for _, summary := range []string{debug, info} {
		t.Run(summary, func(t *testing.T) {
			body := pcommon.NewValueStr("user@mycompany.com")
			tc := testConfig{
				config: &Config{
					AllowAllKeys:  true,
					AllowedValues: []string{`.+@mycompany\.com`},
					BlockedValues: []string{`[a-z]+@[a-z]+\.com`},
					Summary:       summary,
				},
				logBody: &body,
			}

			outLogs := runLogsTest(t, tc)
			outLogBody := outLogs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Body()
			outLogAttrs := outLogs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Attributes()
			assert.Equal(t, pcommon.ValueTypeStr, outLogBody.Type())
			assert.Equal(t, "user@mycompany.com", outLogBody.Str())

			val, found := outLogAttrs.Get(redactionBodyAllowedCount)
			require.True(t, found)
			assert.Equal(t, int64(1), val.Int())

			// The keys list is a debug-only detail; the count is emitted at
			// both levels.
			if summary == debug {
				val, found = outLogAttrs.Get(redactionBodyAllowedKeys)
				require.True(t, found)
				assert.Equal(t, "body", val.Str())
			} else {
				_, found = outLogAttrs.Get(redactionBodyAllowedKeys)
				assert.False(t, found)
			}

			_, found = outLogAttrs.Get(redactionBodyMaskedKeys)
			assert.False(t, found)
			_, found = outLogAttrs.Get(redactionBodyRedactedKeys)
			assert.False(t, found)
		})
	}
}

func TestLogBodyRedactionDifferentTypes(t *testing.T) {
	stringBody := pcommon.NewValueStr("placeholder 4111111111111111")
	tc := testConfig{
		config: &Config{
			AllowedKeys:   []string{"id", "email", "credit_card", "nested", "slice"},
			BlockedValues: []string{"4[0-9]{12}(?:[0-9]{3})?"},
			Summary:       "debug",
		},
		logBody: &stringBody,
	}

	outLogs := runLogsTest(t, tc)
	outLogBody := outLogs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Body()
	outLogAttrs := outLogs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Attributes()
	assert.Equal(t, pcommon.ValueTypeStr, outLogBody.Type())
	assert.Equal(t, "placeholder ****", outLogBody.Str())
	val, found := outLogAttrs.Get(redactionBodyMaskedKeys)
	assert.True(t, found)
	assert.Equal(t, "body", val.Str())
	val, found = outLogAttrs.Get(redactionBodyMaskedCount)
	assert.True(t, found)
	assert.Equal(t, int64(1), val.Int())

	nestedBodyMap := pcommon.NewValueMap()
	nestedBodyMap.Map().PutStr("credit_card", "4111111111111111")
	nestedBodyMap.Map().PutStr("not_allowed_key", "temp")
	nestedBodyMap.Map().PutStr("id", "user123")

	innerMap := nestedBodyMap.Map().PutEmptyMap("nested")
	innerMap.PutStr("credit_card", "4111111111111111")
	innerMap.PutStr("not_allowed_key", "temp")
	innerMap.PutStr("id", "user123")
	innerMap.PutStr("safe_attribute", "4111111111111111")
	innerMap.PutStr("email", "user@mycompany.com")

	slice := nestedBodyMap.Map().PutEmptySlice("slice")
	slice.AppendEmpty().SetStr("4111111111111111")
	slice.AppendEmpty().SetStr("user123")

	tc = testConfig{
		config: &Config{
			AllowedKeys:   []string{"id", "email", "credit_card", "nested", "slice"},
			BlockedValues: []string{"4[0-9]{12}(?:[0-9]{3})?"},
			IgnoredKeys:   []string{"safe_attribute"},
			AllowedValues: []string{".+@mycompany.com"},
			Summary:       "debug",
		},
		logBody: &nestedBodyMap,
	}

	outLogs = runLogsTest(t, tc)

	outLogBody = outLogs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Body()
	assert.Equal(t, pcommon.ValueTypeMap, outLogBody.Type())

	creditCardValue, _ := outLogBody.Map().Get("credit_card")
	assert.Equal(t, "****", creditCardValue.Str())
	_, ok := outLogBody.Map().Get("not_allowed_key")
	assert.False(t, ok)
	id, ok := outLogBody.Map().Get("id")
	assert.True(t, ok)
	assert.Equal(t, "user123", id.Str())

	innerMapValue, _ := outLogBody.Map().Get("nested")
	assert.Equal(t, pcommon.ValueTypeMap, innerMapValue.Type())
	creditCardValue, _ = innerMapValue.Map().Get("credit_card")
	assert.Equal(t, "****", creditCardValue.Str())
	_, ok = innerMapValue.Map().Get("not_allowed_key")
	assert.False(t, ok)
	id, ok = innerMapValue.Map().Get("id")
	assert.True(t, ok)
	assert.Equal(t, "user123", id.Str())

	sliceValue, _ := outLogBody.Map().Get("slice")
	assert.Equal(t, pcommon.ValueTypeSlice, sliceValue.Type())
	assert.Equal(t, "****", sliceValue.Slice().At(0).Str())

	outLogAttrs = outLogs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Attributes()
	val, found = outLogAttrs.Get(redactionBodyRedactedKeys)
	assert.True(t, found)
	assert.Equal(t, "nested.not_allowed_key,not_allowed_key", val.Str())
	val, found = outLogAttrs.Get(redactionBodyRedactedCount)
	assert.True(t, found)
	assert.Equal(t, int64(2), val.Int())
	val, found = outLogAttrs.Get(redactionBodyMaskedKeys)
	assert.True(t, found)
	assert.Equal(t, "credit_card,nested.credit_card,slice.[0]", val.Str())
	val, found = outLogAttrs.Get(redactionBodyMaskedCount)
	assert.True(t, found)
	assert.Equal(t, int64(3), val.Int())
	val, found = outLogAttrs.Get(redactionBodyAllowedKeys)
	assert.True(t, found)
	assert.Equal(t, "nested.email", val.Str())
	val, found = outLogAttrs.Get(redactionBodyAllowedCount)
	assert.True(t, found)
	assert.Equal(t, int64(1), val.Int())
	val, found = outLogAttrs.Get(redactionBodyIgnoredCount)
	assert.True(t, found)
	assert.Equal(t, int64(1), val.Int())
}

func TestLogBodyMaskBlockedKeyPatterns(t *testing.T) {
	body := pcommon.NewValueMap()
	body.Map().PutStr("secret_token", "4111111111111111")
	body.Map().PutStr("id", "user123")

	innerMap := body.Map().PutEmptyMap("nested")
	innerMap.PutStr("secret_id", "some-secret")
	innerMap.PutStr("id", "user123")

	tc := testConfig{
		config: &Config{
			AllowAllKeys:       true,
			BlockedKeyPatterns: []string{"^secret_"},
			Summary:            "debug",
		},
		logBody: &body,
	}

	outLogs := runLogsTest(t, tc)
	outLogBody := outLogs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Body()

	secretToken, ok := outLogBody.Map().Get("secret_token")
	require.True(t, ok)
	assert.Equal(t, "****", secretToken.Str())
	id, ok := outLogBody.Map().Get("id")
	require.True(t, ok)
	assert.Equal(t, "user123", id.Str())

	nested, ok := outLogBody.Map().Get("nested")
	require.True(t, ok)
	secretID, ok := nested.Map().Get("secret_id")
	require.True(t, ok)
	assert.Equal(t, "****", secretID.Str())
	id, ok = nested.Map().Get("id")
	require.True(t, ok)
	assert.Equal(t, "user123", id.Str())

	outLogAttrs := outLogs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Attributes()
	val, found := outLogAttrs.Get(redactionBodyMaskedKeys)
	require.True(t, found)
	assert.Equal(t, "nested.secret_id,secret_token", val.Str())
	val, found = outLogAttrs.Get(redactionBodyMaskedCount)
	require.True(t, found)
	assert.Equal(t, int64(2), val.Int())
}

// TestLogBodyKeyPathsAreBounded validates that the key paths of a deeply nested
// log body are only built for the debug summary, and are cut there. A path is
// held for every level of the walk, so unbounded paths take memory quadratic in
// the nesting depth.
func TestLogBodyKeyPathsAreBounded(t *testing.T) {
	const (
		depth  = 5000
		silent = "silent"
	)
	newBody := func(rootKey string) pcommon.Value {
		body := pcommon.NewValueMap()
		m := body.Map().PutEmptyMap(rootKey)
		for range depth {
			m = m.PutEmptyMap("a")
		}
		m.PutStr("card", "4111111111111111")
		s := m.PutEmptySlice("cards")
		s.AppendEmpty().SetStr("4111111111111111")
		s.AppendEmpty().SetStr("4111111111111111")
		return body
	}

	for _, summary := range []string{debug, info, silent} {
		for _, rootKey := range []string{"root", strings.Repeat("é", maxBodyKeyPathLen)} {
			t.Run(fmt.Sprintf("%s/%d", summary, len(rootKey)), func(t *testing.T) {
				body := newBody(rootKey)
				outLogs := runLogsTest(t, testConfig{
					config: &Config{
						AllowAllKeys:  true,
						BlockedValues: []string{"4[0-9]{12}(?:[0-9]{3})?"},
						Summary:       summary,
					},
					logBody: &body,
				})
				record := outLogs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0)

				// The values are masked however deep they are.
				v, found := record.Body().Map().Get(rootKey)
				require.True(t, found)
				for range depth {
					v, found = v.Map().Get("a")
					require.True(t, found)
				}
				card, found := v.Map().Get("card")
				require.True(t, found)
				assert.Equal(t, "****", card.Str())

				count, found := record.Attributes().Get(redactionBodyMaskedCount)
				assert.Equal(t, summary != silent, found)
				if found {
					assert.Equal(t, int64(3), count.Int())
				}

				keys, found := record.Attributes().Get(redactionBodyMaskedKeys)
				assert.Equal(t, summary == debug, found)
				if !found {
					return
				}
				paths := strings.Split(keys.Str(), attrValuesSeparator)
				require.Len(t, paths, 3)
				for _, path := range paths {
					assert.LessOrEqual(t, len(path), maxBodyKeyPathLen)
					assert.True(t, utf8.ValidString(path))
					if rootKey == "root" {
						assert.True(t, strings.HasPrefix(path, "root.a.a.a."))
					} else {
						assert.True(t, strings.HasPrefix(rootKey, path))
					}
				}
			})
		}
	}
}

// TestLogBodyDeeplyNestedSliceMemory validates that walking a deeply nested
// slice body allocates memory linear in its depth, for every summary level.
func TestLogBodyDeeplyNestedSliceMemory(t *testing.T) {
	const depth = 20_000
	for _, summary := range []string{"silent", info, debug} {
		t.Run(summary, func(t *testing.T) {
			body := pcommon.NewValueSlice()
			s := body.Slice()
			for range depth {
				s = s.AppendEmpty().SetEmptySlice()
			}
			s.AppendEmpty().SetStr("x")
			processor, err := newRedaction(t.Context(), &Config{Summary: summary}, newTestTelemetrySettings(t))
			require.NoError(t, err)

			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			processor.processLogBody(t.Context(), body, pcommon.NewMap())
			runtime.ReadMemStats(&after)
			assert.Less(t, after.TotalAlloc-before.TotalAlloc, uint64(16<<20))
		})
	}
}

func TestBodyKeyPath(t *testing.T) {
	newProcessor := func(summary string) *redaction {
		processor, err := newRedaction(t.Context(), &Config{AllowAllKeys: true, Summary: summary}, newTestTelemetrySettings(t))
		require.NoError(t, err)
		return processor
	}

	// Only the debug summary reports the paths.
	assert.Equal(t, "parent", newProcessor(info).bodyKeyPath("parent", "child"))
	assert.Equal(t, "parent", newProcessor("silent").bodyKeyPath("parent", "child"))

	processor := newProcessor(debug)
	assert.Equal(t, "parent.child", processor.bodyKeyPath("parent", "child"))
	assert.Equal(t, "parent.[0]", processor.bodyKeyPath("parent", "[0]"))

	// A path that fits is kept whole.
	fits := strings.Repeat("k", maxBodyKeyPathLen-len("parent."))
	assert.Equal(t, "parent."+fits, processor.bodyKeyPath("parent", fits))

	// A longer one is cut, and is then shared by everything below it.
	cut := processor.bodyKeyPath("parent", fits+"k")
	assert.Equal(t, "parent."+fits, cut)
	assert.Equal(t, cut, processor.bodyKeyPath(cut, "child"))

	// The cut does not split a UTF-8 sequence.
	cut = processor.bodyKeyPath("parent", strings.Repeat("€", maxBodyKeyPathLen))
	assert.LessOrEqual(t, len(cut), maxBodyKeyPathLen)
	assert.True(t, utf8.ValidString(cut))
	assert.True(t, strings.HasSuffix(cut, "€"))
	assert.Equal(t, cut, processor.bodyKeyPath(cut, "child"))

	// A top-level key can be over the limit itself, and is cut as a parent.
	long := strings.Repeat("é", maxBodyKeyPathLen)
	assert.Equal(t, long[:maxBodyKeyPathLen], processor.bodyKeyPath(long, "child"))
}

// TestBlockedKeyPatternMasksMultilineValueWhole validates that a value whose key
// matches blocked_key_patterns is replaced once, including when it spans lines.
// A blank line is included because ".*" matches the empty string, so the old
// pattern inserted an extra mask there as well as one per line.
func TestBlockedKeyPatternMasksMultilineValueWhole(t *testing.T) {
	const multiline = "-----BEGIN PRIVATE KEY-----\nsecret\n\n-----END PRIVATE KEY-----"

	t.Run("attributes", func(t *testing.T) {
		processor := newMultilineMaskProcessor(t, None)
		attrs := pcommon.NewMap()
		attrs.PutStr("private_key", multiline)
		attrs.PutStr("name", "kept")
		processor.processAttrs(t.Context(), attrs)

		val, found := attrs.Get("private_key")
		require.True(t, found)
		assert.Equal(t, "****", val.Str())
		name, found := attrs.Get("name")
		require.True(t, found)
		assert.Equal(t, "kept", name.Str())
	})

	t.Run("log body", func(t *testing.T) {
		processor := newMultilineMaskProcessor(t, None)
		body := pcommon.NewValueMap()
		body.Map().PutStr("private_key", multiline)
		nested := body.Map().PutEmptyMap("nested")
		nested.PutStr("private_key", multiline)
		nested.PutStr("id", "user123")
		processor.processLogBody(t.Context(), body, pcommon.NewMap())

		masked, ok := body.Map().Get("private_key")
		require.True(t, ok)
		assert.Equal(t, "****", masked.Str())
		nestedVal, ok := body.Map().Get("nested")
		require.True(t, ok)
		masked, ok = nestedVal.Map().Get("private_key")
		require.True(t, ok)
		assert.Equal(t, "****", masked.Str())
		id, ok := nestedVal.Map().Get("id")
		require.True(t, ok)
		assert.Equal(t, "user123", id.Str())
	})

	t.Run("hash", func(t *testing.T) {
		processor := newMultilineMaskProcessor(t, SHA3)
		attrs := pcommon.NewMap()
		attrs.PutStr("private_key", multiline)
		processor.processAttrs(t.Context(), attrs)

		val, found := attrs.Get("private_key")
		require.True(t, found)
		assert.Equal(t, hashString(multiline, sha3.New256()), val.Str())
	})
}

func newMultilineMaskProcessor(t *testing.T, hash HashFunction) *redaction {
	t.Helper()
	processor, err := newRedaction(t.Context(), &Config{
		AllowAllKeys:       true,
		BlockedKeyPatterns: []string{".*private_key.*"},
		HashFunction:       hash,
	}, newTestTelemetrySettings(t))
	require.NoError(t, err)
	return processor
}

// runTest transforms the test input data and passes it through the processor
func runTest(
	t *testing.T,
	cfg testConfig,
) ptrace.Traces {
	inBatch := ptrace.NewTraces()
	rs := inBatch.ResourceSpans().AppendEmpty()
	ils := rs.ScopeSpans().AppendEmpty()

	library := ils.Scope()
	library.SetName("first-library")
	span := ils.Spans().AppendEmpty()
	span.SetName("first-batch-first-span")
	span.SetTraceID([16]byte{1, 2, 3, 4})

	length := len(cfg.allowed) + len(cfg.masked) + len(cfg.redacted) + len(cfg.ignored) + len(cfg.blockedKeys) + len(cfg.allowedValues)
	for k, v := range cfg.allowed {
		v.CopyTo(span.Attributes().PutEmpty(k))
		v.CopyTo(rs.Resource().Attributes().PutEmpty(k))
		v.CopyTo(ils.Scope().Attributes().PutEmpty(k))
	}
	for k, v := range cfg.masked {
		v.CopyTo(span.Attributes().PutEmpty(k))
		v.CopyTo(rs.Resource().Attributes().PutEmpty(k))
		v.CopyTo(ils.Scope().Attributes().PutEmpty(k))
	}
	for k, v := range cfg.allowedValues {
		v.CopyTo(span.Attributes().PutEmpty(k))
		v.CopyTo(rs.Resource().Attributes().PutEmpty(k))
		v.CopyTo(ils.Scope().Attributes().PutEmpty(k))
	}
	for k, v := range cfg.redacted {
		v.CopyTo(span.Attributes().PutEmpty(k))
		v.CopyTo(rs.Resource().Attributes().PutEmpty(k))
		v.CopyTo(ils.Scope().Attributes().PutEmpty(k))
	}
	for k, v := range cfg.blockedKeys {
		v.CopyTo(span.Attributes().PutEmpty(k))
		v.CopyTo(rs.Resource().Attributes().PutEmpty(k))
		v.CopyTo(ils.Scope().Attributes().PutEmpty(k))
	}
	for k, v := range cfg.ignored {
		v.CopyTo(span.Attributes().PutEmpty(k))
		v.CopyTo(rs.Resource().Attributes().PutEmpty(k))
		v.CopyTo(ils.Scope().Attributes().PutEmpty(k))
	}

	assert.Equal(t, span.Attributes().Len(), length)
	assert.Equal(t, ils.Spans().At(0).Attributes().Len(), length)
	assert.Equal(t, inBatch.ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0).Attributes().Len(), length)

	// test
	ctx := t.Context()
	processor, err := newRedaction(ctx, cfg.config, newTestTelemetrySettings(t))
	assert.NoError(t, err)
	outBatch, err := processor.processTraces(ctx, inBatch)

	// verify
	assert.NoError(t, err)
	return outBatch
}

// runLogsTest transforms the test input log data and passes it through the processor
func runLogsTest(
	t *testing.T,
	cfg testConfig,
) plog.Logs {
	inBatch := plog.NewLogs()
	rl := inBatch.ResourceLogs().AppendEmpty()
	ils := rl.ScopeLogs().AppendEmpty()
	_ = rl.ScopeLogs().AppendEmpty()

	library := ils.Scope()
	library.SetName("first-library")
	logEntry := ils.LogRecords().AppendEmpty()
	logEntry.SetTraceID([16]byte{1, 2, 3, 4})
	logEntry.Body().SetEmptyMap()

	length := len(cfg.allowed) + len(cfg.masked) + len(cfg.redacted) + len(cfg.ignored) + len(cfg.blockedKeys) + len(cfg.allowedValues)
	for k, v := range cfg.allowed {
		v.CopyTo(logEntry.Attributes().PutEmpty(k))
		v.CopyTo(logEntry.Body().Map().PutEmpty(k))
		v.CopyTo(rl.Resource().Attributes().PutEmpty(k))
		v.CopyTo(ils.Scope().Attributes().PutEmpty(k))
	}
	for k, v := range cfg.masked {
		v.CopyTo(logEntry.Attributes().PutEmpty(k))
		v.CopyTo(logEntry.Body().Map().PutEmpty(k))
		v.CopyTo(rl.Resource().Attributes().PutEmpty(k))
		v.CopyTo(ils.Scope().Attributes().PutEmpty(k))
	}
	for k, v := range cfg.allowedValues {
		v.CopyTo(logEntry.Attributes().PutEmpty(k))
		v.CopyTo(logEntry.Body().Map().PutEmpty(k))
		v.CopyTo(rl.Resource().Attributes().PutEmpty(k))
		v.CopyTo(ils.Scope().Attributes().PutEmpty(k))
	}
	for k, v := range cfg.redacted {
		v.CopyTo(logEntry.Attributes().PutEmpty(k))
		v.CopyTo(logEntry.Body().Map().PutEmpty(k))
		v.CopyTo(rl.Resource().Attributes().PutEmpty(k))
		v.CopyTo(ils.Scope().Attributes().PutEmpty(k))
	}
	for k, v := range cfg.blockedKeys {
		v.CopyTo(logEntry.Attributes().PutEmpty(k))
		v.CopyTo(logEntry.Body().Map().PutEmpty(k))
		v.CopyTo(rl.Resource().Attributes().PutEmpty(k))
		v.CopyTo(ils.Scope().Attributes().PutEmpty(k))
	}
	for k, v := range cfg.ignored {
		v.CopyTo(logEntry.Attributes().PutEmpty(k))
		v.CopyTo(logEntry.Body().Map().PutEmpty(k))
		v.CopyTo(rl.Resource().Attributes().PutEmpty(k))
		v.CopyTo(ils.Scope().Attributes().PutEmpty(k))
	}
	if cfg.logBody != nil {
		cfg.logBody.CopyTo(logEntry.Body())
	}

	assert.Equal(t, logEntry.Attributes().Len(), length)
	assert.Equal(t, ils.LogRecords().At(0).Attributes().Len(), length)
	assert.Equal(t, inBatch.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Attributes().Len(), length)

	// test
	ctx := t.Context()
	processor, err := newRedaction(ctx, cfg.config, newTestTelemetrySettings(t))
	assert.NoError(t, err)
	outBatch, err := processor.processLogs(ctx, inBatch)

	// verify
	assert.NoError(t, err)
	return outBatch
}

// runMetricsTest transforms the test input metric data and passes it through the processor
func runMetricsTest(
	t *testing.T,
	cfg testConfig,
	metricType pmetric.MetricType,
) pmetric.Metrics {
	inBatch := pmetric.NewMetrics()
	rl := inBatch.ResourceMetrics().AppendEmpty()
	ils := rl.ScopeMetrics().AppendEmpty()

	library := ils.Scope()
	library.SetName("first-library")
	metric := ils.Metrics().AppendEmpty()
	metric.SetDescription("first-batch-first-metric")

	length := len(cfg.allowed) + len(cfg.masked) + len(cfg.redacted) + len(cfg.ignored) + len(cfg.blockedKeys) + len(cfg.allowedValues)

	var dataPointAttrs pcommon.Map
	switch metricType {
	case pmetric.MetricTypeGauge:
		dataPointAttrs = metric.SetEmptyGauge().DataPoints().AppendEmpty().Attributes()
	case pmetric.MetricTypeSum:
		dataPointAttrs = metric.SetEmptySum().DataPoints().AppendEmpty().Attributes()
	case pmetric.MetricTypeHistogram:
		dataPointAttrs = metric.SetEmptyHistogram().DataPoints().AppendEmpty().Attributes()
	case pmetric.MetricTypeExponentialHistogram:
		dataPointAttrs = metric.SetEmptyExponentialHistogram().DataPoints().AppendEmpty().Attributes()
	case pmetric.MetricTypeSummary:
		dataPointAttrs = metric.SetEmptySummary().DataPoints().AppendEmpty().Attributes()
	case pmetric.MetricTypeEmpty:
	}
	for k, v := range cfg.allowed {
		v.CopyTo(dataPointAttrs.PutEmpty(k))
		v.CopyTo(rl.Resource().Attributes().PutEmpty(k))
		v.CopyTo(ils.Scope().Attributes().PutEmpty(k))
	}
	for k, v := range cfg.masked {
		v.CopyTo(dataPointAttrs.PutEmpty(k))
		v.CopyTo(rl.Resource().Attributes().PutEmpty(k))
		v.CopyTo(ils.Scope().Attributes().PutEmpty(k))
	}
	for k, v := range cfg.allowedValues {
		v.CopyTo(dataPointAttrs.PutEmpty(k))
		v.CopyTo(rl.Resource().Attributes().PutEmpty(k))
		v.CopyTo(ils.Scope().Attributes().PutEmpty(k))
	}
	for k, v := range cfg.redacted {
		v.CopyTo(dataPointAttrs.PutEmpty(k))
		v.CopyTo(rl.Resource().Attributes().PutEmpty(k))
		v.CopyTo(ils.Scope().Attributes().PutEmpty(k))
	}
	for k, v := range cfg.blockedKeys {
		v.CopyTo(dataPointAttrs.PutEmpty(k))
		v.CopyTo(rl.Resource().Attributes().PutEmpty(k))
		v.CopyTo(ils.Scope().Attributes().PutEmpty(k))
	}
	for k, v := range cfg.ignored {
		v.CopyTo(dataPointAttrs.PutEmpty(k))
		v.CopyTo(rl.Resource().Attributes().PutEmpty(k))
		v.CopyTo(ils.Scope().Attributes().PutEmpty(k))
	}

	assert.Equal(t, length, dataPointAttrs.Len())
	assert.Equal(t, length, rl.Resource().Attributes().Len())

	// test
	ctx := t.Context()
	processor, err := newRedaction(ctx, cfg.config, newTestTelemetrySettings(t))
	assert.NoError(t, err)
	outBatch, err := processor.processMetrics(ctx, inBatch)

	// verify
	assert.NoError(t, err)
	return outBatch
}

func TestSkipConditionsTraceResource(t *testing.T) {
	inBatch := ptrace.NewTraces()
	rs := inBatch.ResourceSpans().AppendEmpty()
	rs.Resource().Attributes().PutStr("service.name", "payments")
	ss := rs.ScopeSpans().AppendEmpty()
	ss.Scope().Attributes().PutStr("scope.secret", "top-secret")
	span := ss.Spans().AppendEmpty()
	span.Attributes().PutStr("span.secret", "top-secret")

	processor, err := newRedaction(t.Context(), &Config{
		TraceSkipConditions: []string{`resource.attributes["service.name"] == "payments"`},
	}, newTestTelemetrySettings(t))
	require.NoError(t, err)

	out, err := processor.processTraces(t.Context(), inBatch)
	require.NoError(t, err)

	resourceAttrs := out.ResourceSpans().At(0).Resource().Attributes()
	scopeAttrs := out.ResourceSpans().At(0).ScopeSpans().At(0).Scope().Attributes()
	spanAttrs := out.ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0).Attributes()
	serviceName, _ := resourceAttrs.Get("service.name")
	scopeSecret, _ := scopeAttrs.Get("scope.secret")
	spanSecret, _ := spanAttrs.Get("span.secret")
	assert.Equal(t, "payments", serviceName.Str())
	assert.Equal(t, "top-secret", scopeSecret.Str())
	assert.Equal(t, "top-secret", spanSecret.Str())
}

func TestSkipConditionsTraceSpanAndSpanEvent(t *testing.T) {
	t.Run("span", func(t *testing.T) {
		inBatch := ptrace.NewTraces()
		rs := inBatch.ResourceSpans().AppendEmpty()
		rs.Resource().Attributes().PutStr("resource.secret", "hide")
		ss := rs.ScopeSpans().AppendEmpty()
		ss.Scope().Attributes().PutStr("scope.secret", "hide")
		span := ss.Spans().AppendEmpty()
		span.Attributes().PutStr("skip", "true")
		span.Attributes().PutStr("span.secret", "hide")
		event := span.Events().AppendEmpty()
		event.SetName("grpc.timeout")
		event.Attributes().PutStr("event.secret", "hide")

		processor, err := newRedaction(t.Context(), &Config{
			TraceSkipConditions: []string{`span.attributes["skip"] == "true"`},
		}, newTestTelemetrySettings(t))
		require.NoError(t, err)

		out, err := processor.processTraces(t.Context(), inBatch)
		require.NoError(t, err)

		assert.Equal(t, 0, out.ResourceSpans().At(0).Resource().Attributes().Len())
		assert.Equal(t, 0, out.ResourceSpans().At(0).ScopeSpans().At(0).Scope().Attributes().Len())
		spanAttrs := out.ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0).Attributes()
		eventAttrs := out.ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0).Events().At(0).Attributes()
		assert.Equal(t, "hide", spanAttrs.AsRaw()["span.secret"])
		assert.Equal(t, "hide", eventAttrs.AsRaw()["event.secret"])
	})

	t.Run("spanevent", func(t *testing.T) {
		inBatch := ptrace.NewTraces()
		rs := inBatch.ResourceSpans().AppendEmpty()
		ss := rs.ScopeSpans().AppendEmpty()
		span := ss.Spans().AppendEmpty()
		span.Attributes().PutStr("span.secret", "hide")
		skippedEvent := span.Events().AppendEmpty()
		skippedEvent.SetName("grpc.timeout")
		skippedEvent.Attributes().PutStr("event.secret", "hide")
		processedEvent := span.Events().AppendEmpty()
		processedEvent.SetName("other")
		processedEvent.Attributes().PutStr("event.secret", "hide")

		processor, err := newRedaction(t.Context(), &Config{
			TraceSkipConditions: []string{`spanevent.name == "grpc.timeout"`},
		}, newTestTelemetrySettings(t))
		require.NoError(t, err)

		out, err := processor.processTraces(t.Context(), inBatch)
		require.NoError(t, err)

		assert.Equal(t, 0, out.ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0).Attributes().Len())
		firstEventAttrs := out.ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0).Events().At(0).Attributes()
		secondEventAttrs := out.ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0).Events().At(1).Attributes()
		assert.Equal(t, "hide", firstEventAttrs.AsRaw()["event.secret"])
		assert.Equal(t, 0, secondEventAttrs.Len())
	})
}

func TestSkipConditionsLogs(t *testing.T) {
	tc := testConfig{
		config: &Config{
			LogSkipConditions: []string{
				`resource.attributes["service.name"] == "payments"`,
				`log.attributes["skip"] == "true"`,
			},
		},
		allowed: map[string]pcommon.Value{
			"skip": pcommon.NewValueStr("true"),
		},
		masked: map[string]pcommon.Value{
			"log.secret": pcommon.NewValueStr("hide"),
		},
	}

	out := runLogsTest(t, tc)
	resourceAttrs := out.ResourceLogs().At(0).Resource().Attributes()
	scopeAttrs := out.ResourceLogs().At(0).ScopeLogs().At(0).Scope().Attributes()
	logAttrs := out.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Attributes()
	bodyAttrs := out.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Body().Map()

	assert.Equal(t, 0, resourceAttrs.Len())
	assert.Equal(t, 0, scopeAttrs.Len())
	assert.Equal(t, "hide", logAttrs.AsRaw()["log.secret"])
	assert.Equal(t, "hide", bodyAttrs.AsRaw()["log.secret"])
}

func TestSkipConditionsMetrics(t *testing.T) {
	tests := []pmetric.MetricType{
		pmetric.MetricTypeGauge,
		pmetric.MetricTypeSum,
		pmetric.MetricTypeHistogram,
		pmetric.MetricTypeExponentialHistogram,
		pmetric.MetricTypeSummary,
	}

	for _, metricType := range tests {
		t.Run(metricType.String(), func(t *testing.T) {
			tc := testConfig{
				config: &Config{
					MetricSkipConditions: []string{`datapoint.attributes["skip"] == "true"`},
				},
				allowed: map[string]pcommon.Value{
					"skip": pcommon.NewValueStr("true"),
				},
				masked: map[string]pcommon.Value{
					"metric.secret": pcommon.NewValueStr("hide"),
				},
			}

			out := runMetricsTest(t, tc, metricType)
			resourceAttrs := out.ResourceMetrics().At(0).Resource().Attributes()
			scopeAttrs := out.ResourceMetrics().At(0).ScopeMetrics().At(0).Scope().Attributes()
			assert.Equal(t, 0, resourceAttrs.Len())
			assert.Equal(t, 0, scopeAttrs.Len())

			var attrs pcommon.Map
			switch metricType {
			case pmetric.MetricTypeGauge:
				attrs = out.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Gauge().DataPoints().At(0).Attributes()
			case pmetric.MetricTypeSum:
				attrs = out.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Sum().DataPoints().At(0).Attributes()
			case pmetric.MetricTypeHistogram:
				attrs = out.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Histogram().DataPoints().At(0).Attributes()
			case pmetric.MetricTypeExponentialHistogram:
				attrs = out.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).ExponentialHistogram().DataPoints().At(0).Attributes()
			case pmetric.MetricTypeSummary:
				attrs = out.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Summary().DataPoints().At(0).Attributes()
			default:
				t.Fatal("unexpected metric type")
			}
			assert.Equal(t, "hide", attrs.AsRaw()["metric.secret"])
		})
	}
}

func TestSkipConditionsMetricLevel(t *testing.T) {
	tc := testConfig{
		config: &Config{
			MetricSkipConditions: []string{`metric.description == "first-batch-first-metric"`},
		},
		masked: map[string]pcommon.Value{
			"metric.secret": pcommon.NewValueStr("hide"),
		},
	}

	out := runMetricsTest(t, tc, pmetric.MetricTypeGauge)
	attrs := out.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Gauge().DataPoints().At(0).Attributes()
	assert.Equal(t, "hide", attrs.AsRaw()["metric.secret"])
}

func TestSkipConditionHelpers(t *testing.T) {
	settings := newTestTelemetrySettings(t)

	traceSkipper, err := newTraceSkipper(nil, settings)
	require.NoError(t, err)
	require.Nil(t, traceSkipper)

	logSkipper, err := newLogSkipper(nil, settings)
	require.NoError(t, err)
	require.Nil(t, logSkipper)

	metricSkipper, err := newMetricSkipper(nil, settings)
	require.NoError(t, err)
	require.Nil(t, metricSkipper)

	require.Nil(t, newTraceScopeSequence(nil, settings))
	require.Nil(t, newLogScopeSequence(nil, settings))
	require.Nil(t, newMetricScopeSequence(nil, settings))

	_, err = newTraceSkipper([]string{`span.attributes[`}, settings)
	require.Error(t, err)
	_, err = newLogSkipper([]string{`log.attributes[`}, settings)
	require.Error(t, err)
	_, err = newMetricSkipper([]string{`metric.name == `}, settings)
	require.Error(t, err)

	td := ptrace.NewTraces()
	traceRS := td.ResourceSpans().AppendEmpty()
	traceRS.Resource().Attributes().PutStr("service.name", "payments")
	traceSS := traceRS.ScopeSpans().AppendEmpty()
	traceSS.Scope().SetName("first-library")
	traceSpan := traceSS.Spans().AppendEmpty()
	traceSpan.Attributes().PutStr("span.attr", "value")
	traceEvent := traceSpan.Events().AppendEmpty()
	traceEvent.SetName("event")

	traceSkipper, err = newTraceSkipper([]string{`scope.name == "first-library"`}, settings)
	require.NoError(t, err)
	skip, err := traceSkipper.skipScope(t.Context(), traceRS, traceSS)
	require.NoError(t, err)
	assert.True(t, skip)

	ld := plog.NewLogs()
	logRL := ld.ResourceLogs().AppendEmpty()
	logRL.Resource().Attributes().PutStr("service.name", "payments")
	logSL := logRL.ScopeLogs().AppendEmpty()
	logSL.Scope().SetName("first-library")
	logRecord := logSL.LogRecords().AppendEmpty()
	logRecord.Attributes().PutStr("log.attr", "value")

	logSkipper, err = newLogSkipper([]string{
		`resource.attributes["service.name"] == "payments"`,
		`scope.name == "first-library"`,
	}, settings)
	require.NoError(t, err)
	skip, err = logSkipper.skipResource(t.Context(), logRL)
	require.NoError(t, err)
	assert.True(t, skip)
	skip, err = logSkipper.skipScope(t.Context(), logRL, logSL)
	require.NoError(t, err)
	assert.True(t, skip)

	md := pmetric.NewMetrics()
	metricRM := md.ResourceMetrics().AppendEmpty()
	metricRM.Resource().Attributes().PutStr("service.name", "payments")
	metricSM := metricRM.ScopeMetrics().AppendEmpty()
	metricSM.Scope().SetName("first-library")
	metric := metricSM.Metrics().AppendEmpty()
	metric.SetName("requests")
	dp := metric.SetEmptyGauge().DataPoints().AppendEmpty()
	dp.Attributes().PutStr("dp.attr", "value")

	metricSkipper, err = newMetricSkipper([]string{
		`resource.attributes["service.name"] == "payments"`,
		`scope.name == "first-library"`,
	}, settings)
	require.NoError(t, err)
	skip, err = metricSkipper.skipResource(t.Context(), metricRM)
	require.NoError(t, err)
	assert.True(t, skip)
	skip, err = metricSkipper.skipScope(t.Context(), metricRM, metricSM)
	require.NoError(t, err)
	assert.True(t, skip)
}

// BenchmarkRedactSummaryDebug measures the performance impact of running the processor
// with full debug level of output for redacting span attributes not on the allowed
// keys list
func BenchmarkRedactSummaryDebug(b *testing.B) {
	config := &Config{
		AllowedKeys:   []string{"id", "group", "name", "group.id", "member (id)"},
		BlockedValues: []string{"4[0-9]{12}(?:[0-9]{3})?"},
		IgnoredKeys:   []string{"safe_attribute"},
		Summary:       "debug",
	}
	allowed := map[string]pcommon.Value{
		"id":          pcommon.NewValueInt(5),
		"group.id":    pcommon.NewValueStr("some.valid.id"),
		"member (id)": pcommon.NewValueStr("some other valid id"),
	}
	masked := map[string]pcommon.Value{
		"name": pcommon.NewValueStr("placeholder 4111111111111111"),
	}
	ignored := map[string]pcommon.Value{
		"safe_attribute": pcommon.NewValueStr("harmless 4111111111111112"),
	}
	redacted := map[string]pcommon.Value{
		"credit_card": pcommon.NewValueStr("would be nice"),
	}
	ctx := b.Context()
	processor, _ := newRedaction(ctx, config, newTestTelemetrySettings(b))

	for b.Loop() {
		runBenchmark(allowed, redacted, masked, ignored, processor)
	}
}

// BenchmarkMaskSummaryDebug measures the performance impact of running the processor
// with full debug level of output for masking span attribute values on the
// blocked values list
func BenchmarkMaskSummaryDebug(b *testing.B) {
	config := &Config{
		AllowedKeys:   []string{"id", "group", "name", "url"},
		BlockedValues: []string{"4[0-9]{12}(?:[0-9]{3})?", "(http|https|ftp):[\\/]{2}([a-zA-Z0-9\\-\\.]+\\.[a-zA-Z]{2,4})(:[0-9]+)?\\/?([a-zA-Z0-9\\-\\._\\?\\,\\'\\/\\\\\\+&amp;%\\$#\\=~]*)"},
		IgnoredKeys:   []string{"safe_attribute", "also_safe"},
		Summary:       "debug",
	}
	allowed := map[string]pcommon.Value{
		"id":          pcommon.NewValueInt(5),
		"group.id":    pcommon.NewValueStr("some.valid.id"),
		"member (id)": pcommon.NewValueStr("some other valid id"),
	}
	masked := map[string]pcommon.Value{
		"name": pcommon.NewValueStr("placeholder 4111111111111111"),
		"url":  pcommon.NewValueStr("https://www.this_is_testing_url.com"),
	}
	ignored := map[string]pcommon.Value{
		"safe_attribute": pcommon.NewValueStr("suspicious 4111111111111112"),
		"also_safe":      pcommon.NewValueStr("suspicious 4111111111111113"),
	}
	ctx := b.Context()
	processor, _ := newRedaction(ctx, config, newTestTelemetrySettings(b))

	for b.Loop() {
		runBenchmark(allowed, nil, masked, ignored, processor)
	}
}

// BenchmarkMaskBlockedKeyPatterns measures the performance impact of masking span attributes
// whose keys match the blocked key patterns list. Unlike the benchmarks above, which only
// configure blocked values, this one exercises the whole-value masking path.
func BenchmarkMaskBlockedKeyPatterns(b *testing.B) {
	config := &Config{
		AllowAllKeys:       true,
		BlockedKeyPatterns: []string{"^secret_"},
		Summary:            "debug",
	}
	masked := make(map[string]pcommon.Value, 20)
	for i := range 20 {
		masked[fmt.Sprintf("secret_%d", i)] = pcommon.NewValueStr("4111111111111111")
	}
	allowed := map[string]pcommon.Value{
		"id":       pcommon.NewValueStr("some.valid.id"),
		"group.id": pcommon.NewValueStr("some other valid id"),
		"name":     pcommon.NewValueStr("placeholder"),
	}
	ctx := b.Context()
	processor, _ := newRedaction(ctx, config, newTestTelemetrySettings(b))

	b.ReportAllocs()
	for b.Loop() {
		runBenchmark(allowed, nil, masked, nil, processor)
	}
}

// runBenchmark transform benchmark input and runs it through the processor
func runBenchmark(
	allowed map[string]pcommon.Value,
	redacted map[string]pcommon.Value,
	masked map[string]pcommon.Value,
	ignored map[string]pcommon.Value,
	processor *redaction,
) {
	inBatch := ptrace.NewTraces()
	rs := inBatch.ResourceSpans().AppendEmpty()
	ils := rs.ScopeSpans().AppendEmpty()

	library := ils.Scope()
	library.SetName("first-library")
	span := ils.Spans().AppendEmpty()
	span.SetName("first-batch-first-span")
	span.SetTraceID([16]byte{1, 2, 3, 4})

	for k, v := range allowed {
		v.CopyTo(span.Attributes().PutEmpty(k))
	}
	for k, v := range masked {
		v.CopyTo(span.Attributes().PutEmpty(k))
	}
	for k, v := range redacted {
		v.CopyTo(span.Attributes().PutEmpty(k))
	}
	for k, v := range ignored {
		v.CopyTo(span.Attributes().PutEmpty(k))
	}

	_, _ = processor.processTraces(context.Background(), inBatch)
}

func TestURLSanitizationEnabled(t *testing.T) {
	tc := testConfig{
		config: &Config{
			AllowAllKeys: true,
			URLSanitization: url.URLSanitizationConfig{
				Enabled:    true,
				Attributes: []string{"http.url", "url", "request_url"},
			},
			Summary: "debug",
		},
		allowed: map[string]pcommon.Value{
			"http.url":    pcommon.NewValueStr("/users/2"),
			"url":         pcommon.NewValueStr("/products/1/org/3"),
			"request_url": pcommon.NewValueStr("/v1/products/22"),
			"other_field": pcommon.NewValueStr("/not/sanitized/123"),
		},
	}

	outTraces := runTest(t, tc)
	outLogs := runLogsTest(t, tc)
	outMetricsGauge := runMetricsTest(t, tc, pmetric.MetricTypeGauge)

	attrs := []pcommon.Map{
		outTraces.ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0).Attributes(),
		outLogs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Attributes(),
		outMetricsGauge.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Gauge().DataPoints().At(0).Attributes(),
	}

	for _, attr := range attrs {
		httpURL, _ := attr.Get("http.url")
		assert.Equal(t, "/users/*", httpURL.Str())

		url, _ := attr.Get("url")
		assert.Equal(t, "/products/*/org/*", url.Str())

		requestURL, _ := attr.Get("request_url")
		assert.Equal(t, "/v1/products/*", requestURL.Str())

		otherField, _ := attr.Get("other_field")
		assert.Equal(t, "/not/sanitized/123", otherField.Str())
	}
}

func TestURLSanitizationDisabled(t *testing.T) {
	tc := testConfig{
		config: &Config{
			AllowAllKeys: true,
			URLSanitization: url.URLSanitizationConfig{
				Enabled: false,
			},
		},
		allowed: map[string]pcommon.Value{
			"http.url": pcommon.NewValueStr("/v1/products/123"),
			"url":      pcommon.NewValueStr("/users/456/profile"),
		},
	}

	outTraces := runTest(t, tc)
	outLogs := runLogsTest(t, tc)

	attrs := []pcommon.Map{
		outTraces.ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0).Attributes(),
		outLogs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Attributes(),
	}

	for _, attr := range attrs {
		httpURL, _ := attr.Get("http.url")
		assert.Equal(t, "/v1/products/123", httpURL.Str())

		url, _ := attr.Get("url")
		assert.Equal(t, "/users/456/profile", url.Str())
	}
}

func TestURLSanitizationWithBlockedValues(t *testing.T) {
	tc := testConfig{
		config: &Config{
			AllowAllKeys:  true,
			BlockedValues: []string{"4[0-9]{12}(?:[0-9]{3})?"},
			URLSanitization: url.URLSanitizationConfig{
				Enabled:    true,
				Attributes: []string{"http.url"},
			},
			Summary: "debug",
		},
		allowed: map[string]pcommon.Value{
			"http.url":    pcommon.NewValueStr("/v1/products/2"),
			"credit_card": pcommon.NewValueStr("4111111111111111"),
		},
	}

	outTraces := runTest(t, tc)
	attr := outTraces.ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0).Attributes()

	httpURL, _ := attr.Get("http.url")
	assert.Equal(t, "/v1/products/*", httpURL.Str())

	creditCard, _ := attr.Get("credit_card")
	assert.Equal(t, "****", creditCard.Str())

	maskedCount, _ := attr.Get(redactionMaskedCount)
	assert.Equal(t, int64(2), maskedCount.Int())
}

func TestURLSanitizationInLogBody(t *testing.T) {
	bodyWithURL := pcommon.NewValueStr("/users/2")
	tc := testConfig{
		config: &Config{
			AllowAllKeys: true,
			URLSanitization: url.URLSanitizationConfig{
				Enabled: true,
			},
		},
		logBody: &bodyWithURL,
	}

	outLogs := runLogsTest(t, tc)
	outLogBody := outLogs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Body()

	assert.Equal(t, "/users/*", outLogBody.Str())
}

func TestURLSanitizationComplexLogBody(t *testing.T) {
	complexBody := pcommon.NewValueMap()
	complexBody.Map().PutStr("message", "/users/2")
	complexBody.Map().PutStr("url", "/products/1/org/3")

	tc := testConfig{
		config: &Config{
			AllowAllKeys: true,
			URLSanitization: url.URLSanitizationConfig{
				Enabled: true,
			},
		},
		logBody: &complexBody,
	}

	outLogs := runLogsTest(t, tc)
	outLogBody := outLogs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Body()

	message, _ := outLogBody.Map().Get("message")
	assert.Equal(t, "/users/*", message.Str())

	url, _ := outLogBody.Map().Get("url")
	assert.Equal(t, "/products/*/org/*", url.Str())
}

func TestURLSanitizationAttributeFiltering(t *testing.T) {
	tc := testConfig{
		config: &Config{
			AllowAllKeys: true,
			URLSanitization: url.URLSanitizationConfig{
				Enabled:    true,
				Attributes: []string{"http.url"},
			},
		},
		allowed: map[string]pcommon.Value{
			"http.url":  pcommon.NewValueStr("/users/2"),
			"other_url": pcommon.NewValueStr("/users/3"),
		},
	}

	outTraces := runTest(t, tc)
	attr := outTraces.ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0).Attributes()

	// Configured attribute should be sanitized
	httpURL, _ := attr.Get("http.url")
	assert.Equal(t, "/users/*", httpURL.Str())

	otherURL, _ := attr.Get("other_url")
	assert.Equal(t, "/users/3", otherURL.Str())
}

func TestDBObfuscationUsesDBSystemForAttributes(t *testing.T) {
	tc := testConfig{
		config: &Config{
			AllowAllKeys: true,
			DBSanitizer: db.DBSanitizerConfig{
				SQLConfig: db.SQLConfig{
					Enabled:    true,
					Attributes: []string{"db.statement"},
				},
				RedisConfig: db.RedisConfig{
					Enabled:    true,
					Attributes: []string{"db.statement"},
				},
			},
		},
	}

	inBatch := ptrace.NewTraces()
	rs := inBatch.ResourceSpans().AppendEmpty()
	ils := rs.ScopeSpans().AppendEmpty()

	sqlSpan := ils.Spans().AppendEmpty()
	sqlSpan.SetName("SELECT")
	sqlSpan.SetKind(ptrace.SpanKindClient)
	sqlSpan.Attributes().PutStr("db.system", "mysql")
	sqlSpan.Attributes().PutStr("db.statement", "SELECT id, email FROM users WHERE id = 42 AND email = 'foo@example.com'")

	redisSpan := ils.Spans().AppendEmpty()
	redisSpan.SetName("GET")
	redisSpan.SetKind(ptrace.SpanKindClient)
	redisSpan.Attributes().PutStr("db.system", "redis")
	redisSpan.Attributes().PutStr("db.statement", "SET user:12345 my-secret")

	processor, err := newRedaction(t.Context(), tc.config, newTestTelemetrySettings(t))
	require.NoError(t, err)

	outTraces, err := processor.processTraces(t.Context(), inBatch)
	require.NoError(t, err)

	spans := outTraces.ResourceSpans().At(0).ScopeSpans().At(0).Spans()

	sqlStmt, ok := spans.At(0).Attributes().Get("db.statement")
	require.True(t, ok)
	assert.Equal(t, "SELECT id, email FROM users WHERE id = ? AND email = ?", sqlStmt.Str())

	redisStmt, ok := spans.At(1).Attributes().Get("db.statement")
	require.True(t, ok)
	assert.Equal(t, "SET user:12345 ?", redisStmt.Str())
}

func TestDBObfuscationUsesDBSystemNameForAttributes(t *testing.T) {
	tc := testConfig{
		config: &Config{
			AllowAllKeys: true,
			DBSanitizer: db.DBSanitizerConfig{
				SQLConfig: db.SQLConfig{
					Enabled:    true,
					Attributes: []string{"db.statement"},
				},
			},
		},
	}

	inBatch := ptrace.NewTraces()
	rs := inBatch.ResourceSpans().AppendEmpty()
	ils := rs.ScopeSpans().AppendEmpty()

	sqlSpan := ils.Spans().AppendEmpty()
	sqlSpan.SetName("SELECT")
	sqlSpan.SetKind(ptrace.SpanKindClient)
	sqlSpan.Attributes().PutStr("db.system.name", "postgresql")
	sqlSpan.Attributes().PutStr("db.statement", "SELECT email FROM users WHERE email = 'foo@bar.com'")

	processor, err := newRedaction(t.Context(), tc.config, newTestTelemetrySettings(t))
	require.NoError(t, err)

	outTraces, err := processor.processTraces(t.Context(), inBatch)
	require.NoError(t, err)

	stmt, ok := outTraces.ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0).Attributes().Get("db.statement")
	require.True(t, ok)
	assert.Equal(t, "SELECT email FROM users WHERE email = ?", stmt.Str())
}

func TestDBObfuscationUsesDBSystemDialectForAttributes(t *testing.T) {
	cfg := &Config{
		AllowAllKeys: true,
		DBSanitizer: db.DBSanitizerConfig{
			SQLConfig: db.SQLConfig{
				Enabled:    true,
				Attributes: []string{"db.statement"},
			},
		},
	}

	spans := []struct {
		dbSystem  string
		statement string
		expected  string
	}{
		{"postgresql", `SELECT "email" FROM users WHERE id = 42`, `SELECT "email" FROM users WHERE id = ?`},
		{"mysql", `SELECT * FROM users WHERE email = "foo@example.com"`, "SELECT * FROM users WHERE email = ?"},
		{"postgresql", `SELECT "email" FROM users WHERE id = 42`, `SELECT "email" FROM users WHERE id = ?`},
		{"mariadb", `SELECT * FROM users WHERE email = "foo@example.com"`, "SELECT * FROM users WHERE email = ?"},
		{"postgresql", `SELECT * FROM users WHERE username = 'bob\' AND password = 'secret'`, "SELECT * FROM users WHERE username = ? AND password = ?"},
		{"mysql", `SELECT 1`, "SELECT ?"},
		{"postgresql", `SELECT data #> '{a}' FROM t WHERE email = 'dave@example.com'`, "SELECT data #> ? FROM t WHERE email = ?"},
	}

	inBatch := ptrace.NewTraces()
	ils := inBatch.ResourceSpans().AppendEmpty().ScopeSpans().AppendEmpty()
	for _, s := range spans {
		span := ils.Spans().AppendEmpty()
		span.SetName(s.statement)
		span.SetKind(ptrace.SpanKindClient)
		span.Attributes().PutStr("db.system", s.dbSystem)
		span.Attributes().PutStr("db.statement", s.statement)
	}

	processor, err := newRedaction(t.Context(), cfg, newTestTelemetrySettings(t))
	require.NoError(t, err)

	outTraces, err := processor.processTraces(t.Context(), inBatch)
	require.NoError(t, err)

	outSpans := outTraces.ResourceSpans().At(0).ScopeSpans().At(0).Spans()
	for i, s := range spans {
		assert.Equal(t, s.expected, outSpans.At(i).Name())

		stmt, ok := outSpans.At(i).Attributes().Get("db.statement")
		require.True(t, ok)
		assert.Equal(t, s.expected, stmt.Str())
	}
}

func TestDBObfuscationConcurrentProcessingUsesLocalDBSystem(t *testing.T) {
	cfg := &Config{
		AllowAllKeys: true,
		DBSanitizer: db.DBSanitizerConfig{
			SQLConfig: db.SQLConfig{
				Enabled:    true,
				Attributes: []string{"db.statement"},
			},
			RedisConfig: db.RedisConfig{
				Enabled:    true,
				Attributes: []string{"db.statement"},
			},
		},
	}

	processor, err := newRedaction(t.Context(), cfg, newTestTelemetrySettings(t))
	require.NoError(t, err)

	const workers = 16
	var wg sync.WaitGroup
	errCh := make(chan error, workers)
	wg.Add(workers)
	for i := range workers {
		go func(i int) {
			defer wg.Done()

			for range 100 {
				inBatch := ptrace.NewTraces()
				span := inBatch.ResourceSpans().AppendEmpty().ScopeSpans().AppendEmpty().Spans().AppendEmpty()
				span.SetKind(ptrace.SpanKindClient)
				span.Attributes().PutStr("db.statement", "SELECT id FROM accounts WHERE id = 42")
				if i%2 == 0 {
					span.Attributes().PutStr("db.system", "mysql")
				} else {
					span.Attributes().PutStr("db.system", "redis")
				}

				outTraces, err := processor.processTraces(t.Context(), inBatch)
				if err != nil {
					errCh <- err
					return
				}

				stmt, ok := outTraces.ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0).Attributes().Get("db.statement")
				if !ok {
					errCh <- errors.New("missing db.statement")
					return
				}
				if i%2 == 0 {
					if stmt.Str() != "SELECT id FROM accounts WHERE id = ?" {
						errCh <- fmt.Errorf("mysql statement = %q", stmt.Str())
						return
					}
				} else {
					if stmt.Str() != "SELECT id FROM accounts WHERE id = 42" {
						errCh <- fmt.Errorf("redis statement = %q", stmt.Str())
						return
					}
				}
			}
		}(i)
	}
	wg.Wait()
	close(errCh)

	for err := range errCh {
		require.NoError(t, err)
	}
}

func TestDBObfuscationAttributesWithoutDBSystemDoesNothing(t *testing.T) {
	tc := testConfig{
		config: &Config{
			AllowAllKeys: true,
			DBSanitizer: db.DBSanitizerConfig{
				SQLConfig: db.SQLConfig{
					Enabled:    true,
					Attributes: []string{"db.statement"},
				},
				RedisConfig: db.RedisConfig{
					Enabled:    true,
					Attributes: []string{"db.statement"},
				},
			},
		},
	}

	inBatch := ptrace.NewTraces()
	rs := inBatch.ResourceSpans().AppendEmpty()
	ils := rs.ScopeSpans().AppendEmpty()

	sqlSpan := ils.Spans().AppendEmpty()
	sqlSpan.SetName("SELECT")
	sqlSpan.SetKind(ptrace.SpanKindClient)
	sqlSpan.Attributes().PutStr("db.statement", "SELECT id FROM accounts WHERE id = 42")

	redisSpan := ils.Spans().AppendEmpty()
	redisSpan.SetName("GET")
	redisSpan.SetKind(ptrace.SpanKindClient)
	redisSpan.Attributes().PutStr("db.statement", "SET user:999 secret")

	processor, err := newRedaction(t.Context(), tc.config, newTestTelemetrySettings(t))
	require.NoError(t, err)

	outTraces, err := processor.processTraces(t.Context(), inBatch)
	require.NoError(t, err)

	spans := outTraces.ResourceSpans().At(0).ScopeSpans().At(0).Spans()

	sqlStmt, ok := spans.At(0).Attributes().Get("db.statement")
	require.True(t, ok)
	assert.Equal(t, "SELECT id FROM accounts WHERE id = 42", sqlStmt.Str())

	redisStmt, ok := spans.At(1).Attributes().Get("db.statement")
	require.True(t, ok)
	assert.Equal(t, "SET user:999 secret", redisStmt.Str())
}

func TestLogAttributesObfuscationWithoutDBSystem(t *testing.T) {
	cfg := &Config{
		AllowAllKeys: true,
		DBSanitizer: db.DBSanitizerConfig{
			SQLConfig: db.SQLConfig{
				Enabled:    true,
				Attributes: []string{"db.statement"},
			},
		},
	}

	cfg.DBSanitizer.AllowFallbackWithoutSystem = true

	processor, err := newRedaction(t.Context(), cfg, newTestTelemetrySettings(t))
	require.NoError(t, err)

	logs := plog.NewLogs()
	rl := logs.ResourceLogs().AppendEmpty()
	ils := rl.ScopeLogs().AppendEmpty()
	logRecord := ils.LogRecords().AppendEmpty()
	logRecord.Attributes().PutStr("db.statement", "SELECT password FROM users WHERE id = 42")

	outLogs, err := processor.processLogs(t.Context(), logs)
	require.NoError(t, err)

	stmt, ok := outLogs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Attributes().Get("db.statement")
	require.True(t, ok)
	assert.Equal(t, "SELECT password FROM users WHERE id = ?", stmt.Str())
}

func TestMetricAttributesDBObfuscationWithSystem(t *testing.T) {
	cfg := &Config{
		AllowAllKeys: true,
		DBSanitizer: db.DBSanitizerConfig{
			SQLConfig: db.SQLConfig{
				Enabled:    true,
				Attributes: []string{"db.statement"},
			},
		},
	}

	processor, err := newRedaction(t.Context(), cfg, newTestTelemetrySettings(t))
	require.NoError(t, err)

	metrics := pmetric.NewMetrics()
	rm := metrics.ResourceMetrics().AppendEmpty()
	sm := rm.ScopeMetrics().AppendEmpty()
	metric := sm.Metrics().AppendEmpty()
	metric.SetName("request")
	metric.SetEmptyGauge()
	dp := metric.Gauge().DataPoints().AppendEmpty()
	dp.Attributes().PutStr("db.system", "mysql")
	dp.Attributes().PutStr("db.statement", "SELECT id FROM accounts WHERE id = 42")

	outMetrics, err := processor.processMetrics(t.Context(), metrics)
	require.NoError(t, err)

	outAttrs := outMetrics.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Gauge().DataPoints().At(0).Attributes()
	stmt, ok := outAttrs.Get("db.statement")
	require.True(t, ok)
	assert.Equal(t, "SELECT id FROM accounts WHERE id = ?", stmt.Str())
}

func TestMetricAttributesDBObfuscationWithoutSystem(t *testing.T) {
	cfg := &Config{
		AllowAllKeys: true,
		DBSanitizer: db.DBSanitizerConfig{
			SQLConfig: db.SQLConfig{
				Enabled:    true,
				Attributes: []string{"db.statement"},
			},
		},
	}

	processor, err := newRedaction(t.Context(), cfg, newTestTelemetrySettings(t))
	require.NoError(t, err)

	metrics := pmetric.NewMetrics()
	rm := metrics.ResourceMetrics().AppendEmpty()
	sm := rm.ScopeMetrics().AppendEmpty()
	metric := sm.Metrics().AppendEmpty()
	metric.SetName("request")
	metric.SetEmptyGauge()
	dp := metric.Gauge().DataPoints().AppendEmpty()
	dp.Attributes().PutStr("db.statement", "SELECT id FROM accounts WHERE id = 42")

	outMetrics, err := processor.processMetrics(t.Context(), metrics)
	require.NoError(t, err)

	outAttrs := outMetrics.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Gauge().DataPoints().At(0).Attributes()
	stmt, ok := outAttrs.Get("db.statement")
	require.True(t, ok)
	assert.Equal(t, "SELECT id FROM accounts WHERE id = 42", stmt.Str())
}

func TestSanitizeSpanNameFlag(t *testing.T) {
	t.Run("URL/default behavior", func(t *testing.T) {
		tc := testConfig{
			config: &Config{
				AllowAllKeys: true,
				URLSanitization: url.URLSanitizationConfig{
					Enabled: true,
				},
			},
		}

		inBatch := ptrace.NewTraces()
		rs := inBatch.ResourceSpans().AppendEmpty()
		ils := rs.ScopeSpans().AppendEmpty()
		span := ils.Spans().AppendEmpty()
		span.SetName("/users/123/profile")
		span.SetKind(ptrace.SpanKindClient)

		processor, err := newRedaction(t.Context(), tc.config, newTestTelemetrySettings(t))
		require.NoError(t, err)
		outTraces, err := processor.processTraces(t.Context(), inBatch)
		require.NoError(t, err)

		outSpan := outTraces.ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0)
		assert.Equal(t, "/users/*/profile", outSpan.Name())
	})

	t.Run("URL/disabled", func(t *testing.T) {
		sanitizeSpanName := false
		tc := testConfig{
			config: &Config{
				AllowAllKeys: true,
				URLSanitization: url.URLSanitizationConfig{
					Enabled:          true,
					SanitizeSpanName: &sanitizeSpanName,
				},
			},
		}

		inBatch := ptrace.NewTraces()
		rs := inBatch.ResourceSpans().AppendEmpty()
		ils := rs.ScopeSpans().AppendEmpty()
		span := ils.Spans().AppendEmpty()
		span.SetName("/users/123/profile")
		span.SetKind(ptrace.SpanKindClient)

		processor, err := newRedaction(t.Context(), tc.config, newTestTelemetrySettings(t))
		require.NoError(t, err)
		outTraces, err := processor.processTraces(t.Context(), inBatch)
		require.NoError(t, err)

		outSpan := outTraces.ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0)
		assert.Equal(t, "/users/123/profile", outSpan.Name())
	})

	t.Run("URL/explicitly enabled", func(t *testing.T) {
		sanitizeSpanName := true
		tc := testConfig{
			config: &Config{
				AllowAllKeys: true,
				URLSanitization: url.URLSanitizationConfig{
					Enabled:          true,
					SanitizeSpanName: &sanitizeSpanName,
				},
			},
		}

		inBatch := ptrace.NewTraces()
		rs := inBatch.ResourceSpans().AppendEmpty()
		ils := rs.ScopeSpans().AppendEmpty()
		span := ils.Spans().AppendEmpty()
		span.SetName("/users/123/profile")
		span.SetKind(ptrace.SpanKindClient)

		processor, err := newRedaction(t.Context(), tc.config, newTestTelemetrySettings(t))
		require.NoError(t, err)
		outTraces, err := processor.processTraces(t.Context(), inBatch)
		require.NoError(t, err)

		outSpan := outTraces.ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0)
		assert.Equal(t, "/users/*/profile", outSpan.Name())
	})

	t.Run("DB/default behavior", func(t *testing.T) {
		tc := testConfig{
			config: &Config{
				AllowAllKeys: true,
				DBSanitizer: db.DBSanitizerConfig{
					SQLConfig: db.SQLConfig{
						Enabled: true,
					},
				},
			},
		}

		inBatch := ptrace.NewTraces()
		rs := inBatch.ResourceSpans().AppendEmpty()
		ils := rs.ScopeSpans().AppendEmpty()
		span := ils.Spans().AppendEmpty()
		span.SetName("SELECT * FROM users WHERE id = 123")
		span.SetKind(ptrace.SpanKindClient)
		span.Attributes().PutStr("db.system", "mysql")

		processor, err := newRedaction(t.Context(), tc.config, newTestTelemetrySettings(t))
		require.NoError(t, err)
		outTraces, err := processor.processTraces(t.Context(), inBatch)
		require.NoError(t, err)

		outSpan := outTraces.ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0)
		assert.Equal(t, "SELECT * FROM users WHERE id = ?", outSpan.Name())
	})

	t.Run("DB/disabled", func(t *testing.T) {
		sanitizeSpanName := false
		tc := testConfig{
			config: &Config{
				AllowAllKeys: true,
				DBSanitizer: db.DBSanitizerConfig{
					SQLConfig: db.SQLConfig{
						Enabled: true,
					},
					SanitizeSpanName: &sanitizeSpanName,
				},
			},
		}

		inBatch := ptrace.NewTraces()
		rs := inBatch.ResourceSpans().AppendEmpty()
		ils := rs.ScopeSpans().AppendEmpty()
		span := ils.Spans().AppendEmpty()
		span.SetName("SELECT * FROM users WHERE id = 123")
		span.SetKind(ptrace.SpanKindClient)

		processor, err := newRedaction(t.Context(), tc.config, newTestTelemetrySettings(t))
		require.NoError(t, err)
		outTraces, err := processor.processTraces(t.Context(), inBatch)
		require.NoError(t, err)

		outSpan := outTraces.ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0)
		assert.Equal(t, "SELECT * FROM users WHERE id = 123", outSpan.Name())
	})

	t.Run("DB/explicitly enabled", func(t *testing.T) {
		sanitizeSpanName := true
		tc := testConfig{
			config: &Config{
				AllowAllKeys: true,
				DBSanitizer: db.DBSanitizerConfig{
					SQLConfig: db.SQLConfig{
						Enabled: true,
					},
					SanitizeSpanName: &sanitizeSpanName,
				},
			},
		}

		inBatch := ptrace.NewTraces()
		rs := inBatch.ResourceSpans().AppendEmpty()
		ils := rs.ScopeSpans().AppendEmpty()
		span := ils.Spans().AppendEmpty()
		span.SetName("SELECT * FROM users WHERE id = 123")
		span.SetKind(ptrace.SpanKindClient)
		span.Attributes().PutStr("db.system", "mysql")

		processor, err := newRedaction(t.Context(), tc.config, newTestTelemetrySettings(t))
		require.NoError(t, err)
		outTraces, err := processor.processTraces(t.Context(), inBatch)
		require.NoError(t, err)

		outSpan := outTraces.ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0)
		assert.Equal(t, "SELECT * FROM users WHERE id = ?", outSpan.Name())
	})

	t.Run("both URL and DB flags work independently", func(t *testing.T) {
		urlSanitizeSpanName := false
		dbSanitizeSpanName := false
		tc := testConfig{
			config: &Config{
				AllowAllKeys: true,
				URLSanitization: url.URLSanitizationConfig{
					Enabled:          true,
					SanitizeSpanName: &urlSanitizeSpanName,
				},
				DBSanitizer: db.DBSanitizerConfig{
					SQLConfig: db.SQLConfig{
						Enabled: true,
					},
					SanitizeSpanName: &dbSanitizeSpanName,
				},
			},
		}

		inBatch := ptrace.NewTraces()
		rs := inBatch.ResourceSpans().AppendEmpty()
		ils := rs.ScopeSpans().AppendEmpty()
		span := ils.Spans().AppendEmpty()
		span.SetName("/api/users/123")
		span.SetKind(ptrace.SpanKindClient)

		processor, err := newRedaction(t.Context(), tc.config, newTestTelemetrySettings(t))
		require.NoError(t, err)
		outTraces, err := processor.processTraces(t.Context(), inBatch)
		require.NoError(t, err)

		outSpan := outTraces.ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0)
		assert.Equal(t, "/api/users/123", outSpan.Name())
	})
}

func TestURLSanitizationOnAttributes(t *testing.T) {
	cfg := &Config{
		AllowAllKeys: true,
		URLSanitization: url.URLSanitizationConfig{
			Enabled:    true,
			Attributes: []string{"http.url"},
		},
	}

	inBatch := ptrace.NewTraces()
	rs := inBatch.ResourceSpans().AppendEmpty()
	ils := rs.ScopeSpans().AppendEmpty()
	span := ils.Spans().AppendEmpty()
	span.SetName("test-span")
	span.Attributes().PutStr("http.url", "/api/users/12345/profile")

	processor, err := newRedaction(t.Context(), cfg, newTestTelemetrySettings(t))
	require.NoError(t, err)
	outTraces, err := processor.processTraces(t.Context(), inBatch)
	require.NoError(t, err)

	outSpan := outTraces.ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0)
	val, ok := outSpan.Attributes().Get("http.url")
	require.True(t, ok)
	assert.Equal(t, "/api/users/*/profile", val.Str())
}

func TestDBObfuscationOnLogBody(t *testing.T) {
	cfg := &Config{
		AllowAllKeys: true,
		DBSanitizer: db.DBSanitizerConfig{
			SQLConfig: db.SQLConfig{
				Enabled: true,
			},
			AllowFallbackWithoutSystem: true,
		},
	}

	inLogs := plog.NewLogs()
	rl := inLogs.ResourceLogs().AppendEmpty()
	ils := rl.ScopeLogs().AppendEmpty()
	logRecord := ils.LogRecords().AppendEmpty()
	logRecord.Body().SetStr("SELECT password FROM users WHERE id = 42")

	processor, err := newRedaction(t.Context(), cfg, newTestTelemetrySettings(t))
	require.NoError(t, err)
	outLogs, err := processor.processLogs(t.Context(), inLogs)
	require.NoError(t, err)

	outLog := outLogs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0)
	assert.Equal(t, "SELECT password FROM users WHERE id = ?", outLog.Body().Str())
}

func TestURLSanitizationOnLogBody(t *testing.T) {
	cfg := &Config{
		AllowAllKeys: true,
		URLSanitization: url.URLSanitizationConfig{
			Enabled: true,
		},
	}

	inLogs := plog.NewLogs()
	rl := inLogs.ResourceLogs().AppendEmpty()
	ils := rl.ScopeLogs().AppendEmpty()
	logRecord := ils.LogRecords().AppendEmpty()
	logRecord.Body().SetStr("/api/orders/12345/details")

	processor, err := newRedaction(t.Context(), cfg, newTestTelemetrySettings(t))
	require.NoError(t, err)
	outLogs, err := processor.processLogs(t.Context(), inLogs)
	require.NoError(t, err)

	outLog := outLogs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0)
	assert.Equal(t, "/api/orders/*/details", outLog.Body().Str())
}

func TestDBObfuscationErrorInAttribute(t *testing.T) {
	cfg := &Config{
		AllowAllKeys: true,
		DBSanitizer: db.DBSanitizerConfig{
			SQLConfig: db.SQLConfig{
				Enabled:    true,
				Attributes: []string{"db.statement"},
			},
		},
	}

	inBatch := ptrace.NewTraces()
	rs := inBatch.ResourceSpans().AppendEmpty()
	ils := rs.ScopeSpans().AppendEmpty()
	span := ils.Spans().AppendEmpty()
	span.SetName("test-span")
	span.Attributes().PutStr("db.system", "mysql")
	span.Attributes().PutStr("db.statement", "SELECT * FROM users WHERE id = 123")

	processor, err := newRedaction(t.Context(), cfg, newTestTelemetrySettings(t))
	require.NoError(t, err)
	outTraces, err := processor.processTraces(t.Context(), inBatch)
	require.NoError(t, err)

	outSpan := outTraces.ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0)
	val, ok := outSpan.Attributes().Get("db.statement")
	require.True(t, ok)
	assert.Equal(t, "SELECT * FROM users WHERE id = ?", val.Str())
}

func TestMaskingStringIsAppliedToLogs(t *testing.T) {
	cfg := &Config{
		AllowAllKeys:  true,
		MaskingString: "[REDACTED]",
		BlockedValues: []string{"4[0-9]{12}(?:[0-9]{3})?"},
	}

	logs := plog.NewLogs()
	rl := logs.ResourceLogs().AppendEmpty()
	ils := rl.ScopeLogs().AppendEmpty()
	logRecord := ils.LogRecords().AppendEmpty()
	logRecord.Body().SetStr("credit card 4111111111111111")
	logRecord.Attributes().PutStr("credit.card", "4111111111111111")

	logRecordWithMap := ils.LogRecords().AppendEmpty()
	lrMap := logRecordWithMap.Body().SetEmptyMap()
	lrMap.PutStr("cc", "4111111111111111")

	processor, err := newRedaction(t.Context(), cfg, newTestTelemetrySettings(t))
	require.NoError(t, err)
	outLogs, err := processor.processLogs(t.Context(), logs)
	require.NoError(t, err)

	outLog := outLogs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0)
	assert.Equal(t, "credit card [REDACTED]", outLog.Body().Str())
	creditCardAttr, ok := outLog.Attributes().Get("credit.card")
	assert.True(t, ok)
	assert.Equal(t, "[REDACTED]", creditCardAttr.AsString())

	outLogWithMap := outLogs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(1)
	ccFromBodyMap, ok := outLogWithMap.Body().Map().Get("cc")
	assert.True(t, ok)
	assert.Equal(t, "[REDACTED]", ccFromBodyMap.Str())
}

func TestMaskingStringIsAppliedToSpanAttributesAndEvents(t *testing.T) {
	cfg := &Config{
		AllowAllKeys:  true,
		MaskingString: "[REDACTED]",
		BlockedValues: []string{"4[0-9]{12}(?:[0-9]{3})?"},
	}

	inBatch := ptrace.NewTraces()
	rs := inBatch.ResourceSpans().AppendEmpty()
	ils := rs.ScopeSpans().AppendEmpty()
	span := ils.Spans().AppendEmpty()
	span.SetName("test-span")

	span.Attributes().PutStr("credit.card", "4111111111111111")

	spanEvent := span.Events().AppendEmpty()
	spanEvent.SetName("test-event")
	spanEvent.Attributes().PutStr("cc", "4111111111111111")

	processor, err := newRedaction(t.Context(), cfg, newTestTelemetrySettings(t))
	require.NoError(t, err)
	outTraces, err := processor.processTraces(t.Context(), inBatch)
	require.NoError(t, err)

	outTrace := outTraces.ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0)
	creditCardAttr, ok := outTrace.Attributes().Get("credit.card")
	assert.True(t, ok)
	assert.Equal(t, "[REDACTED]", creditCardAttr.Str())
	outSpanEvent := outTrace.Events().At(0)
	ccFromSpanEvent, ok := outSpanEvent.Attributes().Get("cc")
	assert.True(t, ok)
	assert.Equal(t, "[REDACTED]", ccFromSpanEvent.Str())
}

func TestMaskingStringIsAppliedToMetrics(t *testing.T) {
	cfg := &Config{
		AllowAllKeys:  true,
		MaskingString: "[REDACTED]",
		BlockedValues: []string{"4[0-9]{12}(?:[0-9]{3})?"},
	}

	metrics := pmetric.NewMetrics()
	rm := metrics.ResourceMetrics().AppendEmpty()
	sm := rm.ScopeMetrics().AppendEmpty()
	metric := sm.Metrics().AppendEmpty()
	metric.SetName("request")
	metric.SetEmptyGauge()
	dp := metric.Gauge().DataPoints().AppendEmpty()
	dp.Attributes().PutStr("credit.card", "4111111111111111")

	processor, err := newRedaction(t.Context(), cfg, newTestTelemetrySettings(t))
	require.NoError(t, err)
	outMetrics, err := processor.processMetrics(t.Context(), metrics)
	require.NoError(t, err)
	outAttrs := outMetrics.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Gauge().DataPoints().At(0).Attributes()
	creditCardAttr, ok := outAttrs.Get("credit.card")
	assert.True(t, ok)
	assert.Equal(t, "[REDACTED]", creditCardAttr.Str())
}

func TestSkipConditionsTraceSeesUnredactedResource(t *testing.T) {
	inBatch := ptrace.NewTraces()
	rs := inBatch.ResourceSpans().AppendEmpty()
	rs.Resource().Attributes().PutStr("tenant", "internal")
	ss := rs.ScopeSpans().AppendEmpty()
	skipped := ss.Spans().AppendEmpty()
	skipped.SetName("s")
	skipped.Attributes().PutStr("span.secret", "hide")
	other := ss.Spans().AppendEmpty()
	other.SetName("other")
	other.Attributes().PutStr("span.secret", "hide")

	processor, err := newRedaction(t.Context(), &Config{
		TraceSkipConditions: []string{`span.name == "s" and resource.attributes["tenant"] == "internal"`},
	}, newTestTelemetrySettings(t))
	require.NoError(t, err)

	out, err := processor.processTraces(t.Context(), inBatch)
	require.NoError(t, err)

	outRS := out.ResourceSpans().At(0)
	spans := outRS.ScopeSpans().At(0).Spans()
	assert.Equal(t, "hide", spans.At(0).Attributes().AsRaw()["span.secret"])
	assert.Equal(t, 0, spans.At(1).Attributes().Len())
	_, ok := outRS.Resource().Attributes().Get("tenant")
	assert.False(t, ok, "resource attribute must still be redacted")
}

func TestSkipConditionsRuntimeErrorRedacts(t *testing.T) {
	inBatch := ptrace.NewTraces()
	span := inBatch.ResourceSpans().AppendEmpty().ScopeSpans().AppendEmpty().Spans().AppendEmpty()
	span.Attributes().PutStr("payload", "not json")
	span.Attributes().PutStr("span.secret", "hide")

	processor, err := newRedaction(t.Context(), &Config{
		TraceSkipConditions: []string{`ParseJSON(span.attributes["payload"])["a"] == "b"`},
	}, newTestTelemetrySettings(t))
	require.NoError(t, err)

	out, err := processor.processTraces(t.Context(), inBatch)
	require.NoError(t, err)

	attrs := out.ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0).Attributes()
	_, ok := attrs.Get("span.secret")
	assert.False(t, ok)
}

func TestConfigValidateSkipConditions(t *testing.T) {
	tests := []struct {
		name    string
		cfg     Config
		wantErr string
	}{
		{
			name: "valid",
			cfg: Config{
				TraceSkipConditions:  []string{`span.name == "s"`, `resource.attributes["a"] == "b"`},
				LogSkipConditions:    []string{`log.attributes["a"] == "b"`},
				MetricSkipConditions: []string{`datapoint.attributes["a"] == "b"`},
			},
		},
		{
			name:    "syntax error",
			cfg:     Config{TraceSkipConditions: []string{`span.attributes[`}},
			wantErr: "invalid trace_skip_conditions",
		},
		{
			name:    "wrong context",
			cfg:     Config{TraceSkipConditions: []string{`log.attributes["x"] == "y"`}},
			wantErr: "invalid trace_skip_conditions",
		},
		{
			name:    "wrong context for logs",
			cfg:     Config{LogSkipConditions: []string{`span.name == "s"`}},
			wantErr: "invalid log_skip_conditions",
		},
		{
			name:    "wrong context for metrics",
			cfg:     Config{MetricSkipConditions: []string{`log.body == "s"`}},
			wantErr: "invalid metric_skip_conditions",
		},
		{
			name:    "no context prefix",
			cfg:     Config{TraceSkipConditions: []string{`attributes["x"] == "y"`}},
			wantErr: "invalid trace_skip_conditions",
		},
		{
			name: "context-like token in string value",
			cfg:  Config{TraceSkipConditions: []string{`span.attributes["note"] == "see log.body for details"`}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.cfg.Validate()
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tt.wantErr)
			t.Log(err)
		})
	}
}

// TestSkipConditionsDoNotLogTelemetry checks that evaluating skip conditions
// does not write the unredacted telemetry to the collector logs, even with
// debug logging enabled.
func TestSkipConditionsDoNotLogTelemetry(t *testing.T) {
	var logged bytes.Buffer
	core := zapcore.NewCore(zapcore.NewJSONEncoder(zap.NewProductionEncoderConfig()), zapcore.AddSync(&logged), zapcore.DebugLevel)
	settings := componenttest.NewNopTelemetrySettings()
	settings.Logger = zap.New(core)

	processor, err := newRedaction(t.Context(), &Config{
		LogSkipConditions: []string{`log.attributes["skip"] == "true"`},
	}, settings)
	require.NoError(t, err)

	inBatch := plog.NewLogs()
	record := inBatch.ResourceLogs().AppendEmpty().ScopeLogs().AppendEmpty().LogRecords().AppendEmpty()
	record.Attributes().PutStr("skip", "false")
	record.Attributes().PutStr("log.secret", "super-secret-value")
	record.Body().SetStr("super-secret-value")

	_, err = processor.processLogs(t.Context(), inBatch)
	require.NoError(t, err)

	assert.NotContains(t, logged.String(), "super-secret-value")
}

func newRedactGroupProcessor(t *testing.T, cfg *Config) *redaction {
	t.Helper()
	processor, err := newRedaction(t.Context(), cfg, newTestTelemetrySettings(t))
	require.NoError(t, err)
	return processor
}

func maskWithBlockedValue(t *testing.T, cfg *Config, input string) string {
	t.Helper()
	processor := newRedactGroupProcessor(t, cfg)
	require.Len(t, processor.blockRegexList, 1)
	return processor.maskBlockedValue(input, processor.blockRegexList[0])
}

func sha3Hex(input string) string {
	sum := sha3.Sum256([]byte(input))
	return hex.EncodeToString(sum[:])
}

func hmacSHA256Hex(key, input string) string {
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write([]byte(input))
	return hex.EncodeToString(mac.Sum(nil))
}

func TestRedactGroupIndexesKeepsEveryNamedGroup(t *testing.T) {
	t.Parallel()

	re := regexp.MustCompile(`user=(?P<redact>\w+)&pass=(?P<redact>\w+)`)
	require.Equal(t, 1, re.SubexpIndex(redactGroupName))
	require.Equal(t, []int{1, 2}, redactGroupIndexes(re))
}

func TestMaskBlockedValueRedactGroup(t *testing.T) {
	t.Parallel()

	const passwordPattern = `[?&](?i:password)=(?P<redact>[^&#\s]*)`
	const vendorPattern = `//api\.vendor\.example\.com/[^#\s]*[?&]account_id=(?P<redact>[^&#\s]*)`

	tests := []struct {
		name     string
		pattern  string
		input    string
		expected string
	}{
		{
			name:     "issue row 1",
			pattern:  passwordPattern,
			input:    "https://a.example.com/feed?password=s3cr3t&x=1",
			expected: "https://a.example.com/feed?password=****&x=1",
		},
		{
			name:     "issue row 2",
			pattern:  vendorPattern,
			input:    "https://api.vendor.example.com/v1/data?account_id=123&q=1",
			expected: "https://api.vendor.example.com/v1/data?account_id=****&q=1",
		},
		{
			name:     "case kept many matches",
			pattern:  passwordPattern,
			input:    "https://a.example.com/feed?password=a&PassWord=b",
			expected: "https://a.example.com/feed?password=****&PassWord=****",
		},
		{
			name:     "short syntax",
			pattern:  `pw=(?<redact>\w+)`,
			input:    "pw=abc",
			expected: "pw=****",
		},
		{
			name:     "two groups",
			pattern:  `user=(?P<redact>\w+)&pass=(?P<redact>\w+)`,
			input:    "x?user=bob&pass=pw1&z",
			expected: "x?user=****&pass=****&z",
		},
		{
			name:     "nested groups",
			pattern:  `(?P<redact>a(?P<redact>b)c)`,
			input:    "xabcx",
			expected: "x****x",
		},
		{
			name:     "nested trailing empty group",
			pattern:  `(?P<redact>a(?P<redact>b*))`,
			input:    "a",
			expected: "****",
		},
		{
			name:     "nested empty groups",
			pattern:  `x=(?P<redact>(?P<redact>))`,
			input:    "x=",
			expected: "x=****",
		},
		{
			name:     "partial participation",
			pattern:  `user=(?P<redact>\w+)(?:&pass=(?P<redact>\w+))?`,
			input:    "user=bob",
			expected: "user=****",
		},
		{
			name:     "fallback alternation",
			pattern:  `pw=(?P<redact>\w+)|\d{4}-\d{4}`,
			input:    "1234-5678 pw=abc",
			expected: "**** pw=****",
		},
		{
			name:     "fallback optional absent",
			pattern:  `id(?:=(?P<redact>\w+))?`,
			input:    "id;",
			expected: "****;",
		},
		{
			name:     "empty group",
			pattern:  `password=(?P<redact>[^&]*)`,
			input:    "a?password=&b",
			expected: "a?password=****&b",
		},
		{
			name:     "utf-8",
			pattern:  `name=(?P<redact>[^&]+)`,
			input:    "name=José&x",
			expected: "name=****&x",
		},
		{
			name:     "adjacent matches",
			pattern:  `(?P<redact>\d{2})`,
			input:    "1234",
			expected: "********",
		},
		{
			name:     "empty whole match",
			pattern:  `(?P<redact>a*)`,
			input:    "b",
			expected: "****b****",
		},
		{
			name:     "lock no groups",
			pattern:  `4[0-9]{12}(?:[0-9]{3})?`,
			input:    "4111111111111111",
			expected: "****",
		},
		{
			name:     "lock unnamed group",
			pattern:  `(\d{4}-){3}\d{4}`,
			input:    "card 1111-2222-3333-4444",
			expected: "card ****",
		},
		{
			name:     "lock readme mastercard",
			pattern:  `(5[1-5][0-9]{14})`,
			input:    "5555555555554444",
			expected: "****",
		},
		{
			name:     "lock other named groups",
			pattern:  `ZXlK(?:(?P<alg>aGJHY2lPaU)|(?P<apu>aGNIVWlPaU))[A-Za-z0-9]+`,
			input:    "ZXlKaGJHY2lPaUpJVXpJMU5pSjk",
			expected: "****",
		},
		{
			name:     "case sensitive Redact",
			pattern:  `(?P<Redact>\w+)`,
			input:    "secret",
			expected: "****",
		},
		{
			name:     "case sensitive REDACT",
			pattern:  `(?P<REDACT>\w+)`,
			input:    "secret",
			expected: "****",
		},
		{
			name:     "multiline around group",
			pattern:  `password=(?P<redact>[^\n]+)`,
			input:    "user=a\npassword=s3cr3t\nkeep=1",
			expected: "user=a\npassword=****\nkeep=1",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := maskWithBlockedValue(t, &Config{BlockedValues: []string{tt.pattern}}, tt.input)
			assert.Equal(t, tt.expected, got)
		})
	}

	t.Run("invalid utf-8 bytes preserved", func(t *testing.T) {
		t.Parallel()
		input := "name=\xffsecret&x"
		got := maskWithBlockedValue(t, &Config{BlockedValues: []string{`name=(?P<redact>[^&]+)`}}, input)
		assert.Equal(t, "name=****&x", got)
	})
}

func TestRedactGroupHashing(t *testing.T) {
	t.Parallel()

	t.Run("sha3 hashes group text only", func(t *testing.T) {
		t.Parallel()
		got := maskWithBlockedValue(t, &Config{
			BlockedValues: []string{`[?&](?i:password)=(?P<redact>[^&#\s]*)`},
			HashFunction:  SHA3,
		}, "https://a.example.com/feed?password=s3cr3t&x=1")
		assert.Equal(t, "https://a.example.com/feed?password="+sha3Hex("s3cr3t")+"&x=1", got)
	})

	t.Run("hmac-sha256 hashes group text only", func(t *testing.T) {
		t.Parallel()
		key := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		got := maskWithBlockedValue(t, &Config{
			BlockedValues: []string{`[?&](?i:password)=(?P<redact>[^&#\s]*)`},
			HashFunction:  HMACSHA256,
			HMACKey:       configopaque.String(key),
		}, "https://a.example.com/feed?password=s3cr3t&x=1")
		assert.Equal(t, "https://a.example.com/feed?password="+hmacSHA256Hex(key, "s3cr3t")+"&x=1", got)
	})

	t.Run("non-redact pattern hashes whole match", func(t *testing.T) {
		t.Parallel()
		got := maskWithBlockedValue(t, &Config{
			BlockedValues: []string{`4[0-9]{12}(?:[0-9]{3})?`},
			HashFunction:  SHA3,
		}, "4111111111111111")
		assert.Equal(t, sha3Hex("4111111111111111"), got)
	})

	t.Run("empty group is hashed", func(t *testing.T) {
		t.Parallel()
		got := maskWithBlockedValue(t, &Config{
			BlockedValues: []string{`password=(?P<redact>[^&]*)`},
			HashFunction:  SHA3,
		}, "a?password=&b")
		assert.Equal(t, "a?password="+sha3Hex("")+"&b", got)
	})

	t.Run("fallback hashes whole match", func(t *testing.T) {
		t.Parallel()
		got := maskWithBlockedValue(t, &Config{
			BlockedValues: []string{`pw=(?P<redact>\w+)|\d{4}-\d{4}`},
			HashFunction:  SHA3,
		}, "1234-5678")
		assert.Equal(t, sha3Hex("1234-5678"), got)
	})

	t.Run("custom masking string", func(t *testing.T) {
		t.Parallel()
		got := maskWithBlockedValue(t, &Config{
			BlockedValues: []string{`[?&](?i:password)=(?P<redact>[^&#\s]*)`},
			MaskingString: "***",
		}, "https://a.example.com/feed?password=s3cr3t&x=1")
		assert.Equal(t, "https://a.example.com/feed?password=***&x=1", got)
	})
}

func TestRedactGroupAcrossSignals(t *testing.T) {
	t.Parallel()

	cfg := &Config{
		AllowAllKeys:  true,
		BlockedValues: []string{`[?&](?i:password)=(?P<redact>[^&#\s]*)`},
	}
	processor := newRedactGroupProcessor(t, cfg)
	const input = "https://a.example.com/feed?password=s3cr3t&x=1"
	const want = "https://a.example.com/feed?password=****&x=1"

	t.Run("traces", func(t *testing.T) {
		inBatch := ptrace.NewTraces()
		rs := inBatch.ResourceSpans().AppendEmpty()
		rs.Resource().Attributes().PutStr("resource.url", input)
		ss := rs.ScopeSpans().AppendEmpty()
		ss.Scope().Attributes().PutStr("scope.url", input)
		span := ss.Spans().AppendEmpty()
		span.Attributes().PutStr("span.url", input)
		event := span.Events().AppendEmpty()
		event.Attributes().PutStr("event.url", input)

		out, err := processor.processTraces(t.Context(), inBatch)
		require.NoError(t, err)
		outRS := out.ResourceSpans().At(0)
		outSS := outRS.ScopeSpans().At(0)
		outSpan := outSS.Spans().At(0)
		assert.Equal(t, want, outRS.Resource().Attributes().AsRaw()["resource.url"])
		assert.Equal(t, want, outSS.Scope().Attributes().AsRaw()["scope.url"])
		assert.Equal(t, want, outSpan.Attributes().AsRaw()["span.url"])
		assert.Equal(t, want, outSpan.Events().At(0).Attributes().AsRaw()["event.url"])
	})

	t.Run("logs", func(t *testing.T) {
		logs := plog.NewLogs()
		rl := logs.ResourceLogs().AppendEmpty()
		rl.Resource().Attributes().PutStr("resource.url", input)
		sl := rl.ScopeLogs().AppendEmpty()
		sl.Scope().Attributes().PutStr("scope.url", input)
		record := sl.LogRecords().AppendEmpty()
		record.Attributes().PutStr("log.url", input)
		record.Body().SetStr(input)

		mapRecord := sl.LogRecords().AppendEmpty()
		body := mapRecord.Body().SetEmptyMap()
		nested := body.PutEmptyMap("nested")
		nested.PutStr("url", input)
		slice := body.PutEmptySlice("items")
		slice.AppendEmpty().SetStr(input)

		out, err := processor.processLogs(t.Context(), logs)
		require.NoError(t, err)
		outRL := out.ResourceLogs().At(0)
		outSL := outRL.ScopeLogs().At(0)
		outRecord := outSL.LogRecords().At(0)
		assert.Equal(t, want, outRL.Resource().Attributes().AsRaw()["resource.url"])
		assert.Equal(t, want, outSL.Scope().Attributes().AsRaw()["scope.url"])
		assert.Equal(t, want, outRecord.Attributes().AsRaw()["log.url"])
		assert.Equal(t, want, outRecord.Body().Str())

		outMap := outSL.LogRecords().At(1).Body().Map()
		nestedOut, ok := outMap.Get("nested")
		require.True(t, ok)
		urlVal, ok := nestedOut.Map().Get("url")
		require.True(t, ok)
		assert.Equal(t, want, urlVal.Str())
		items, ok := outMap.Get("items")
		require.True(t, ok)
		assert.Equal(t, want, items.Slice().At(0).Str())
	})

	t.Run("metrics", func(t *testing.T) {
		metrics := pmetric.NewMetrics()
		rm := metrics.ResourceMetrics().AppendEmpty()
		rm.Resource().Attributes().PutStr("resource.url", input)
		sm := rm.ScopeMetrics().AppendEmpty()
		sm.Scope().Attributes().PutStr("scope.url", input)
		metric := sm.Metrics().AppendEmpty()
		metric.SetEmptyGauge()
		dp := metric.Gauge().DataPoints().AppendEmpty()
		dp.Attributes().PutStr("dp.url", input)

		out, err := processor.processMetrics(t.Context(), metrics)
		require.NoError(t, err)
		outRM := out.ResourceMetrics().At(0)
		outSM := outRM.ScopeMetrics().At(0)
		assert.Equal(t, want, outRM.Resource().Attributes().AsRaw()["resource.url"])
		assert.Equal(t, want, outSM.Scope().Attributes().AsRaw()["scope.url"])
		assert.Equal(t, want, outSM.Metrics().At(0).Gauge().DataPoints().At(0).Attributes().AsRaw()["dp.url"])
	})
}

func TestRedactGroupAllTypesSummaryAndPrecedence(t *testing.T) {
	t.Parallel()

	t.Run("redact all types masks group of int string form", func(t *testing.T) {
		t.Parallel()
		processor := newRedactGroupProcessor(t, &Config{
			AllowAllKeys:   true,
			RedactAllTypes: true,
			BlockedValues:  []string{`1(?P<redact>2)3`},
		})
		attrs := pcommon.NewMap()
		attrs.PutInt("code", 123)
		processor.processAttrs(t.Context(), attrs)
		value, found := attrs.Get("code")
		require.True(t, found)
		assert.Equal(t, "1****3", value.Str())
	})

	t.Run("summary records key once", func(t *testing.T) {
		t.Parallel()
		processor := newRedactGroupProcessor(t, &Config{
			AllowAllKeys:  true,
			BlockedValues: []string{`[?&](?i:password)=(?P<redact>[^&#\s]*)`},
			Summary:       debug,
		})
		attrs := pcommon.NewMap()
		attrs.PutStr("url", "https://a.example.com/feed?password=s3cr3t&x=1")
		processor.processAttrs(t.Context(), attrs)
		keys, found := attrs.Get(redactionMaskedKeys)
		require.True(t, found)
		assert.Equal(t, "url", keys.Str())
		count, found := attrs.Get(redactionMaskedCount)
		require.True(t, found)
		assert.Equal(t, int64(1), count.Int())
		url, found := attrs.Get("url")
		require.True(t, found)
		assert.Equal(t, "https://a.example.com/feed?password=****&x=1", url.Str())
	})

	t.Run("allowed values take precedence", func(t *testing.T) {
		t.Parallel()
		processor := newRedactGroupProcessor(t, &Config{
			AllowAllKeys:  true,
			BlockedValues: []string{`[?&](?i:password)=(?P<redact>[^&#\s]*)`},
			AllowedValues: []string{`password=s3cr3t`},
		})
		attrs := pcommon.NewMap()
		attrs.PutStr("url", "https://a.example.com/feed?password=s3cr3t&x=1")
		processor.processAttrs(t.Context(), attrs)
		url, found := attrs.Get("url")
		require.True(t, found)
		assert.Equal(t, "https://a.example.com/feed?password=s3cr3t&x=1", url.Str())
	})

	t.Run("later pattern can match kept context", func(t *testing.T) {
		t.Parallel()
		processor := newRedactGroupProcessor(t, &Config{
			AllowAllKeys: true,
			BlockedValues: []string{
				`user=(?P<redact>\w+)`,
				`user=\*\*\*\*&id=\d+`,
			},
		})
		attrs := pcommon.NewMap()
		attrs.PutStr("login", "user=bob&id=1")
		processor.processAttrs(t.Context(), attrs)
		login, found := attrs.Get("login")
		require.True(t, found)
		assert.Equal(t, "****", login.Str())
	})

	t.Run("blocked key patterns ignore redact group name", func(t *testing.T) {
		t.Parallel()
		processor := newRedactGroupProcessor(t, &Config{
			AllowAllKeys:       true,
			BlockedKeyPatterns: []string{`(?P<redact>secret)`},
		})
		attrs := pcommon.NewMap()
		attrs.PutStr("secret", "keep-prefix-s3cr3t")
		processor.processAttrs(t.Context(), attrs)
		secret, found := attrs.Get("secret")
		require.True(t, found)
		assert.Equal(t, "****", secret.Str())
	})

	t.Run("reentry with masking string is a no-op", func(t *testing.T) {
		t.Parallel()
		processor := newRedactGroupProcessor(t, &Config{
			AllowAllKeys:  true,
			BlockedValues: []string{`[?&](?i:password)=(?P<redact>[^&#\s]*)`},
			Summary:       debug,
		})
		attrs := pcommon.NewMap()
		attrs.PutStr("url", "https://a.example.com/feed?password=s3cr3t&x=1")
		processor.processAttrs(t.Context(), attrs)
		processor.processAttrs(t.Context(), attrs)

		url, found := attrs.Get("url")
		require.True(t, found)
		assert.Equal(t, "https://a.example.com/feed?password=****&x=1", url.Str())
		count, found := attrs.Get(redactionMaskedCount)
		require.True(t, found)
		assert.Equal(t, int64(1), count.Int())
		keys, found := attrs.Get(redactionMaskedKeys)
		require.True(t, found)
		assert.Equal(t, "url", keys.Str())
	})

	t.Run("log body audit attributes", func(t *testing.T) {
		t.Parallel()
		processor := newRedactGroupProcessor(t, &Config{
			AllowAllKeys:  true,
			BlockedValues: []string{`[?&](?i:password)=(?P<redact>[^&#\s]*)`},
			Summary:       debug,
		})

		logs := plog.NewLogs()
		record := logs.ResourceLogs().AppendEmpty().ScopeLogs().AppendEmpty().LogRecords().AppendEmpty()
		record.Body().SetStr("https://a.example.com/feed?password=s3cr3t&x=1")
		_, err := processor.processLogs(t.Context(), logs)
		require.NoError(t, err)
		out := logs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0)
		assert.Equal(t, "https://a.example.com/feed?password=****&x=1", out.Body().Str())
		keys, found := out.Attributes().Get(redactionBodyMaskedKeys)
		require.True(t, found)
		assert.Equal(t, "body", keys.Str())
		count, found := out.Attributes().Get(redactionBodyMaskedCount)
		require.True(t, found)
		assert.Equal(t, int64(1), count.Int())

		mapLogs := plog.NewLogs()
		mapRecord := mapLogs.ResourceLogs().AppendEmpty().ScopeLogs().AppendEmpty().LogRecords().AppendEmpty()
		nested := mapRecord.Body().SetEmptyMap().PutEmptyMap("nested")
		nested.PutStr("url", "https://a.example.com/feed?password=s3cr3t&x=1")
		_, err = processor.processLogs(t.Context(), mapLogs)
		require.NoError(t, err)
		outMap := mapLogs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0)
		keys, found = outMap.Attributes().Get(redactionBodyMaskedKeys)
		require.True(t, found)
		assert.Equal(t, "nested.url", keys.Str())
		count, found = outMap.Attributes().Get(redactionBodyMaskedCount)
		require.True(t, found)
		assert.Equal(t, int64(1), count.Int())
	})
}

func BenchmarkMaskBlockedValuesRedactGroup(b *testing.B) {
	plain := &Config{
		AllowAllKeys:  true,
		BlockedValues: []string{`[?&](?i:password)=[^&#\s]*`},
	}
	grouped := &Config{
		AllowAllKeys:  true,
		BlockedValues: []string{`[?&](?i:password)=(?P<redact>[^&#\s]*)`},
	}
	masked := map[string]pcommon.Value{
		"url": pcommon.NewValueStr("https://a.example.com/feed?password=s3cr3t&x=1"),
	}
	allowed := map[string]pcommon.Value{
		"id": pcommon.NewValueStr("some.valid.id"),
	}

	b.Run("plain", func(b *testing.B) {
		processor, err := newRedaction(b.Context(), plain, newTestTelemetrySettings(b))
		require.NoError(b, err)
		b.ReportAllocs()
		for b.Loop() {
			runBenchmark(allowed, nil, masked, nil, processor)
		}
	})
	b.Run("redact", func(b *testing.B) {
		processor, err := newRedaction(b.Context(), grouped, newTestTelemetrySettings(b))
		require.NoError(b, err)
		b.ReportAllocs()
		for b.Loop() {
			runBenchmark(allowed, nil, masked, nil, processor)
		}
	})
}

func BenchmarkMaskBlockedValue(b *testing.B) {
	plainProc, err := newRedaction(b.Context(), &Config{
		BlockedValues: []string{`[?&](?i:password)=[^&#\s]*`},
	}, newTestTelemetrySettings(b))
	require.NoError(b, err)
	redactProc, err := newRedaction(b.Context(), &Config{
		BlockedValues: []string{`[?&](?i:password)=(?P<redact>[^&#\s]*)`},
	}, newTestTelemetrySettings(b))
	require.NoError(b, err)

	plainBV := plainProc.blockRegexList[0]
	redactBV := redactProc.blockRegexList[0]
	matching := "https://a.example.com/feed?password=s3cr3t&x=1"
	nonMatching := "https://a.example.com/feed?user=alice&x=1"
	multi := "https://a.example.com/feed?password=a&PassWord=b"

	cases := []struct {
		name  string
		proc  *redaction
		bv    blockedValue
		input string
	}{
		{"plain/match", plainProc, plainBV, matching},
		{"plain/miss", plainProc, plainBV, nonMatching},
		{"plain/multi", plainProc, plainBV, multi},
		{"redact/match", redactProc, redactBV, matching},
		{"redact/miss", redactProc, redactBV, nonMatching},
		{"redact/multi", redactProc, redactBV, multi},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if tc.bv.re.MatchString(tc.input) {
					_ = tc.proc.maskBlockedValue(tc.input, tc.bv)
				}
			}
		})
	}
}
