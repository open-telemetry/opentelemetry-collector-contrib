// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package redactionprocessor // import "github.com/open-telemetry/opentelemetry-collector-contrib/processor/redactionprocessor"

//nolint:gosec
import (
	"context"
	"crypto/hmac"
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha3"
	"crypto/sha512"
	"encoding/hex"
	"fmt"
	"hash"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/config/configopaque"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/redactionprocessor/internal/db"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/redactionprocessor/internal/url"
)

const attrValuesSeparator = ","

// maxBodyKeyPathLen bounds, in bytes, the key path under which the debug
// summary reports a value nested in a log body.
const maxBodyKeyPathLen = 1024

// maskAllValuesRegex masks a whole value, for keys matching the blocked key patterns.
// (?s) makes '.' match newlines. Without it, ReplaceAll treats each line as its
// own match, so a multi-line value is masked once per line and the line breaks remain.
var maskAllValuesRegex = regexp.MustCompile("(?s).*")

type redaction struct {
	// Attribute keys allowed in a span
	allowList map[string]string
	// Attribute keys ignored in a span
	ignoreList map[string]string
	// Attribute key patterns ignored in a span
	ignoreKeyRegexList []*regexp.Regexp
	// Attribute values blocked in a span
	blockRegexList []blockedValue
	// Attribute values allowed in a span
	allowRegexList []*regexp.Regexp
	// Attribute keys blocked in a span
	blockKeyRegexList []*regexp.Regexp
	// Hash function to hash blocked values
	hashFunction HashFunction
	// Redaction processor configuration
	config *Config
	// Logger
	logger *zap.Logger
	// URL sanitizer
	urlSanitizer *url.URLSanitizer
	// Database obfuscator
	dbObfuscator *db.Obfuscator
	// Conditional skip evaluators
	traceSkipper  *traceSkipper
	logSkipper    *logSkipper
	metricSkipper *metricSkipper
	// Masking string used to replace masked values
	maskingString string
}

// newRedaction creates a new instance of the redaction processor
func newRedaction(ctx context.Context, config *Config, settings component.TelemetrySettings) (*redaction, error) {
	allowList := makeAllowList(config)
	ignoreList := makeIgnoreList(config)
	ignoreKeysRegexList, err := makeRegexList(ctx, config.IgnoredKeyPatterns)
	if err != nil {
		// TODO: Placeholder for an error metric in the next PR
		return nil, fmt.Errorf("failed to process ignore keys list: %w", err)
	}
	blockRegexList, err := makeBlockedValues(config.BlockedValues)
	if err != nil {
		// TODO: Placeholder for an error metric in the next PR
		return nil, fmt.Errorf("failed to process block list: %w", err)
	}
	blockKeysRegexList, err := makeRegexList(ctx, config.BlockedKeyPatterns)
	if err != nil {
		// TODO: Placeholder for an error metric in the next PR
		return nil, fmt.Errorf("failed to process block keys list: %w", err)
	}

	allowRegexList, err := makeRegexList(ctx, config.AllowedValues)
	if err != nil {
		// TODO: Placeholder for an error metric in the next PR
		return nil, fmt.Errorf("failed to process allow list: %w", err)
	}

	var urlSanitizer *url.URLSanitizer
	if config.URLSanitization.Enabled {
		urlSanitizer, err = url.NewURLSanitizer(config.URLSanitization)
		if err != nil {
			return nil, fmt.Errorf("failed to create URL sanitizer: %w", err)
		}
	}
	dbObfuscator := db.NewObfuscator(config.DBSanitizer, settings.Logger)
	// OTTL logs the telemetry it evaluates at debug level. Skip conditions run on
	// data before it is redacted, so they get a no-op logger to keep that data
	// out of the collector logs. Invalid conditions are still returned as errors.
	skipSettings := settings
	skipSettings.Logger = zap.NewNop()
	traceSkipper, err := newTraceSkipper(config.TraceSkipConditions, skipSettings)
	if err != nil {
		return nil, fmt.Errorf("failed to create trace skip conditions: %w", err)
	}
	logSkipper, err := newLogSkipper(config.LogSkipConditions, skipSettings)
	if err != nil {
		return nil, fmt.Errorf("failed to create log skip conditions: %w", err)
	}
	metricSkipper, err := newMetricSkipper(config.MetricSkipConditions, skipSettings)
	if err != nil {
		return nil, fmt.Errorf("failed to create metric skip conditions: %w", err)
	}

	maskingString := "****"
	if config.MaskingString != "" {
		maskingString = config.MaskingString
	}

	return &redaction{
		allowList:          allowList,
		ignoreList:         ignoreList,
		ignoreKeyRegexList: ignoreKeysRegexList,
		blockRegexList:     blockRegexList,
		allowRegexList:     allowRegexList,
		blockKeyRegexList:  blockKeysRegexList,
		hashFunction:       config.HashFunction,
		config:             config,
		logger:             settings.Logger,
		urlSanitizer:       urlSanitizer,
		dbObfuscator:       dbObfuscator,
		traceSkipper:       traceSkipper,
		logSkipper:         logSkipper,
		metricSkipper:      metricSkipper,
		maskingString:      maskingString,
	}, nil
}

// processTraces implements ProcessMetricsFunc. It processes the incoming data
// and returns the data to be sent to the next component
func (s *redaction) processTraces(ctx context.Context, batch ptrace.Traces) (ptrace.Traces, error) {
	for i := 0; i < batch.ResourceSpans().Len(); i++ {
		rs := batch.ResourceSpans().At(i)
		if err := s.processResourceSpan(ctx, rs); err != nil {
			return batch, err
		}
	}
	return batch, nil
}

func (s *redaction) processLogs(ctx context.Context, logs plog.Logs) (plog.Logs, error) {
	for i := 0; i < logs.ResourceLogs().Len(); i++ {
		rl := logs.ResourceLogs().At(i)
		if err := s.processResourceLog(ctx, rl); err != nil {
			return logs, err
		}
	}
	return logs, nil
}

func (s *redaction) processMetrics(ctx context.Context, metrics pmetric.Metrics) (pmetric.Metrics, error) {
	for i := 0; i < metrics.ResourceMetrics().Len(); i++ {
		rm := metrics.ResourceMetrics().At(i)
		if err := s.processResourceMetric(ctx, rm); err != nil {
			return metrics, err
		}
	}
	return metrics, nil
}

// processResourceSpan processes the RS and all of its spans and then returns the last
// view metric context. The context can be used for tests
func (s *redaction) processResourceSpan(ctx context.Context, rs ptrace.ResourceSpans) error {
	skip, err := s.traceSkipper.skipResource(ctx, rs)
	if err != nil {
		return err
	}
	if skip {
		return nil
	}

	rsAttrs := rs.Resource().Attributes()

	// Parents are redacted after their children, so skip conditions see the original values.

	for j := 0; j < rs.ScopeSpans().Len(); j++ {
		ils := rs.ScopeSpans().At(j)
		skip, err = s.traceSkipper.skipScope(ctx, rs, ils)
		if err != nil {
			return err
		}
		if skip {
			continue
		}
		scopeAttrs := ils.Scope().Attributes()
		for k := 0; k < ils.Spans().Len(); k++ {
			span := ils.Spans().At(k)
			skip, err = s.traceSkipper.skipSpan(ctx, rs, ils, span)
			if err != nil {
				return err
			}
			if skip {
				continue
			}
			spanAttrs := span.Attributes()
			// Read the database system before processAttrs can remove or mask it,
			// so the span name is sanitized with the same system as the attributes.
			dbSystem := db.GetDBSystem(spanAttrs)

			// Span events are processed first, because their conditions can read span attributes.
			if err := s.processSpanEvents(ctx, rs, ils, span, span.Events()); err != nil {
				return err
			}

			s.processAttrs(ctx, spanAttrs)

			s.sanitizeSpanName(span, dbSystem)
		}
		s.processAttrs(ctx, scopeAttrs)
	}
	s.processAttrs(ctx, rsAttrs)
	return nil
}

func (s *redaction) processSpanEvents(ctx context.Context, rs ptrace.ResourceSpans, ss ptrace.ScopeSpans, span ptrace.Span, events ptrace.SpanEventSlice) error {
	for i := 0; i < events.Len(); i++ {
		skip, err := s.traceSkipper.skipSpanEvent(ctx, rs, ss, span, events.At(i))
		if err != nil {
			return err
		}
		if skip {
			continue
		}
		s.processAttrs(ctx, events.At(i).Attributes())
	}
	return nil
}

// processResourceLog processes the log resource and all of its logs and then returns the last
// view metric context. The context can be used for tests
func (s *redaction) processResourceLog(ctx context.Context, rl plog.ResourceLogs) error {
	skip, err := s.logSkipper.skipResource(ctx, rl)
	if err != nil {
		return err
	}
	if skip {
		return nil
	}

	rsAttrs := rl.Resource().Attributes()

	// Parents are redacted after their children, so skip conditions see the original values.

	for j := 0; j < rl.ScopeLogs().Len(); j++ {
		ils := rl.ScopeLogs().At(j)
		skip, err = s.logSkipper.skipScope(ctx, rl, ils)
		if err != nil {
			return err
		}
		if skip {
			continue
		}
		scopeAttrs := ils.Scope().Attributes()
		for k := 0; k < ils.LogRecords().Len(); k++ {
			log := ils.LogRecords().At(k)
			skip, err = s.logSkipper.skipLogRecord(ctx, rl, ils, log)
			if err != nil {
				return err
			}
			if skip {
				continue
			}
			s.processAttrs(ctx, log.Attributes())
			s.processLogBody(ctx, log.Body(), log.Attributes())
		}
		s.processAttrs(ctx, scopeAttrs)
	}
	s.processAttrs(ctx, rsAttrs)
	return nil
}

func (s *redaction) processLogBody(ctx context.Context, body pcommon.Value, attributes pcommon.Map) {
	var redactedKeys, maskedKeys, allowedKeys, ignoredKeys []string

	switch body.Type() {
	case pcommon.ValueTypeMap:
		var redactedBodyKeys []string
		body.Map().Range(func(k string, v pcommon.Value) bool {
			if s.shouldIgnoreKey(k) {
				ignoredKeys = append(ignoredKeys, k)
				return true
			}
			if s.shouldRedactKey(k) {
				redactedBodyKeys = append(redactedBodyKeys, k)
				return true
			}
			if s.shouldMaskKey(k) {
				maskedKeys = append(maskedKeys, k)
				v.SetStr(s.maskValue(v.Str(), maskAllValuesRegex))
				return true
			}
			s.redactLogBodyRecursive(ctx, k, v, &redactedKeys, &maskedKeys, &allowedKeys, &ignoredKeys)
			return true
		})
		for _, k := range redactedBodyKeys {
			body.Map().Remove(k)
			redactedKeys = append(redactedKeys, k)
		}
	case pcommon.ValueTypeSlice:
		for i := 0; i < body.Slice().Len(); i++ {
			s.redactLogBodyRecursive(ctx, fmt.Sprintf("[%d]", i), body.Slice().At(i), &redactedKeys, &maskedKeys, &allowedKeys, &ignoredKeys)
		}
	default:
		strVal := body.AsString()
		if s.shouldAllowValue(strVal) {
			allowedKeys = append(allowedKeys, "body")
		} else {
			processedValue := s.processStringValueForLogBody(strVal)
			if strVal != processedValue {
				maskedKeys = append(maskedKeys, "body")
				body.SetStr(processedValue)
			}
		}
	}

	s.addMetaAttrs(redactedKeys, attributes, redactionBodyRedactedKeys, redactionBodyRedactedCount, true)
	s.addMetaAttrs(maskedKeys, attributes, redactionBodyMaskedKeys, redactionBodyMaskedCount, true)
	s.addMetaAttrs(allowedKeys, attributes, redactionBodyAllowedKeys, redactionBodyAllowedCount, false)
	s.addMetaAttrs(ignoredKeys, attributes, "", redactionBodyIgnoredCount, false)
}

func (s *redaction) redactLogBodyRecursive(ctx context.Context, key string, value pcommon.Value, redactedKeys, maskedKeys, allowedKeys, ignoredKeys *[]string) {
	switch value.Type() {
	case pcommon.ValueTypeMap:
		var redactedCurrentValueKeys []string
		value.Map().Range(func(k string, v pcommon.Value) bool {
			if s.shouldIgnoreKey(k) {
				// Ignored keys are only counted, never listed, so no path is built.
				*ignoredKeys = append(*ignoredKeys, k)
				return true
			}
			if s.shouldRedactKey(k) {
				redactedCurrentValueKeys = append(redactedCurrentValueKeys, k)
				return true
			}
			keyWithPath := s.bodyKeyPath(key, k)
			if s.shouldMaskKey(k) {
				*maskedKeys = append(*maskedKeys, keyWithPath)
				v.SetStr(s.maskValue(v.Str(), maskAllValuesRegex))
				return true
			}
			s.redactLogBodyRecursive(ctx, keyWithPath, v, redactedKeys, maskedKeys, allowedKeys, ignoredKeys)
			return true
		})
		for _, k := range redactedCurrentValueKeys {
			value.Map().Remove(k)
			keyWithPath := s.bodyKeyPath(key, k)
			*redactedKeys = append(*redactedKeys, keyWithPath)
		}
	case pcommon.ValueTypeSlice:
		for i := 0; i < value.Slice().Len(); i++ {
			keyWithPath := s.bodyKeyPath(key, fmt.Sprintf("[%d]", i))
			s.redactLogBodyRecursive(ctx, keyWithPath, value.Slice().At(i), redactedKeys, maskedKeys, allowedKeys, ignoredKeys)
		}
	default:
		strVal := value.AsString()
		if s.shouldAllowValue(strVal) {
			*allowedKeys = append(*allowedKeys, key)
			return
		}
		processedValue := s.processStringValueForLogBody(strVal)
		if strVal != processedValue {
			*maskedKeys = append(*maskedKeys, key)
			value.SetStr(processedValue)
		}
	}
}

// bodyKeyPath returns the name under which the value at child, nested in the
// log body value named parent, is reported. Only the debug summary shows these
// names; the other levels just count them, so no path is built for those.
//
// A path stays referenced for as long as the walk is below it, and once more
// for every value reported under it. Unbounded, the paths of a body nested d
// levels deep take memory quadratic in d, so a path is cut at
// maxBodyKeyPathLen. One that has come within a UTF-8 sequence of the limit is
// final, and is shared by everything below it.
func (s *redaction) bodyKeyPath(parent, child string) string {
	if s.config.Summary != debug {
		return parent
	}
	if len(parent) > maxBodyKeyPathLen-utf8.UTFMax {
		return truncateUTF8(parent, maxBodyKeyPathLen)
	}
	return parent + "." + truncateUTF8(child, maxBodyKeyPathLen-len(parent)-len("."))
}

// truncateUTF8 cuts s to at most limit bytes without splitting a UTF-8 sequence.
func truncateUTF8(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	for limit > 0 && !utf8.RuneStart(s[limit]) {
		limit--
	}
	return s[:limit]
}

func (s *redaction) processResourceMetric(ctx context.Context, rm pmetric.ResourceMetrics) error {
	skip, err := s.metricSkipper.skipResource(ctx, rm)
	if err != nil {
		return err
	}
	if skip {
		return nil
	}

	rsAttrs := rm.Resource().Attributes()

	// Parents are redacted after their children, so skip conditions see the original values.

	for j := 0; j < rm.ScopeMetrics().Len(); j++ {
		ils := rm.ScopeMetrics().At(j)
		skip, err = s.metricSkipper.skipScope(ctx, rm, ils)
		if err != nil {
			return err
		}
		if skip {
			continue
		}
		scopeAttrs := ils.Scope().Attributes()
		for k := 0; k < ils.Metrics().Len(); k++ {
			metric := ils.Metrics().At(k)
			skip, err = s.metricSkipper.skipMetric(ctx, rm, ils, metric)
			if err != nil {
				return err
			}
			if skip {
				continue
			}
			switch metric.Type() {
			case pmetric.MetricTypeGauge:
				dps := metric.Gauge().DataPoints()
				for i := 0; i < dps.Len(); i++ {
					skip, err = s.metricSkipper.skipNumberDataPoint(ctx, rm, ils, metric, dps.At(i))
					if err != nil {
						return err
					}
					if skip {
						continue
					}
					s.processAttrs(ctx, dps.At(i).Attributes())
				}
			case pmetric.MetricTypeSum:
				dps := metric.Sum().DataPoints()
				for i := 0; i < dps.Len(); i++ {
					skip, err = s.metricSkipper.skipNumberDataPoint(ctx, rm, ils, metric, dps.At(i))
					if err != nil {
						return err
					}
					if skip {
						continue
					}
					s.processAttrs(ctx, dps.At(i).Attributes())
				}
			case pmetric.MetricTypeHistogram:
				dps := metric.Histogram().DataPoints()
				for i := 0; i < dps.Len(); i++ {
					skip, err = s.metricSkipper.skipHistogramDataPoint(ctx, rm, ils, metric, dps.At(i))
					if err != nil {
						return err
					}
					if skip {
						continue
					}
					s.processAttrs(ctx, dps.At(i).Attributes())
				}
			case pmetric.MetricTypeExponentialHistogram:
				dps := metric.ExponentialHistogram().DataPoints()
				for i := 0; i < dps.Len(); i++ {
					skip, err = s.metricSkipper.skipExponentialHistogramDataPoint(ctx, rm, ils, metric, dps.At(i))
					if err != nil {
						return err
					}
					if skip {
						continue
					}
					s.processAttrs(ctx, dps.At(i).Attributes())
				}
			case pmetric.MetricTypeSummary:
				dps := metric.Summary().DataPoints()
				for i := 0; i < dps.Len(); i++ {
					skip, err = s.metricSkipper.skipSummaryDataPoint(ctx, rm, ils, metric, dps.At(i))
					if err != nil {
						return err
					}
					if skip {
						continue
					}
					s.processAttrs(ctx, dps.At(i).Attributes())
				}
			case pmetric.MetricTypeEmpty:
			}
		}
		s.processAttrs(ctx, scopeAttrs)
	}
	s.processAttrs(ctx, rsAttrs)
	return nil
}

// processAttrs redacts the attributes of a resource span or a span
func (s *redaction) processAttrs(_ context.Context, attributes pcommon.Map) {
	// TODO: Use the context for recording metrics
	var redactedKeys, maskedKeys, allowedKeys, ignoredKeys []string

	dbSystem := db.GetDBSystem(attributes)

	// Identify attributes to redact and mask in the following sequence
	// 1. Make a list of attribute keys to redact
	// 2. Mask any blocked values for the other attributes
	// 3. Delete the attributes from 1
	//
	// This sequence satisfies these performance constraints:
	// - Only range through all attributes once
	// - Don't mask any values if the whole attribute is slated for deletion
	for k, value := range attributes.All() {
		if isSummaryAttr(k) {
			// Summary attributes describe the processor's own work, so they are
			// never masked, obfuscated or counted as user data: doing so
			// corrupts the summary, and under RedactAllTypes it rewrites the
			// `*.count` integers as strings, silently resetting the running
			// totals at the next hop. When the summary is enabled they pass
			// through untouched and addMetaAttrs merges into them, so the
			// summary accumulates across a chain of redaction processors.
			// When it is silent the processor disowns them, so a strict egress
			// processor can still strip an upstream audit trail.
			if !s.summaryEnabled() && s.shouldRedactKey(k) {
				redactedKeys = append(redactedKeys, k)
			}
			continue
		}
		if s.shouldIgnoreKey(k) {
			ignoredKeys = append(ignoredKeys, k)
			continue
		}
		if s.shouldRedactKey(k) {
			redactedKeys = append(redactedKeys, k)
			continue
		}
		strVal := value.Str()
		if s.config.RedactAllTypes {
			strVal = value.AsString()
		}

		if s.shouldAllowValue(strVal) {
			allowedKeys = append(allowedKeys, k)
			continue
		}
		if s.shouldMaskKey(k) {
			maskedKeys = append(maskedKeys, k)
			maskedValue := s.maskValue(strVal, maskAllValuesRegex)
			value.SetStr(maskedValue)
			continue
		}
		processedString := s.processStringValueForAttribute(strVal, k, dbSystem)
		if processedString != strVal {
			maskedKeys = append(maskedKeys, k)
			value.SetStr(processedString)
		}
	}

	// Delete the attributes on the redaction list
	for _, k := range redactedKeys {
		attributes.Remove(k)
	}
	// Add diagnostic information to the span
	s.addMetaAttrs(redactedKeys, attributes, redactionRedactedKeys, redactionRedactedCount, true)
	s.addMetaAttrs(maskedKeys, attributes, redactionMaskedKeys, redactionMaskedCount, true)
	s.addMetaAttrs(allowedKeys, attributes, redactionAllowedKeys, redactionAllowedCount, false)
	s.addMetaAttrs(ignoredKeys, attributes, "", redactionIgnoredCount, false)
}

// mask returns what replaces one masked text: masking_string, or the text's hash.
//
//nolint:gosec
func (s *redaction) mask(text string) string {
	switch s.hashFunction {
	case SHA1:
		return hashString(text, sha1.New())
	case SHA3:
		return hashString(text, hash.Hash(sha3.New256()))
	case MD5:
		return hashString(text, md5.New())
	case HMACSHA256:
		return hashStringHMAC(text, s.config.HMACKey, sha256.New)
	case HMACSHA512:
		return hashStringHMAC(text, s.config.HMACKey, sha512.New)
	default:
		return s.maskingString
	}
}

func (s *redaction) maskValue(val string, regex *regexp.Regexp) string {
	return regex.ReplaceAllStringFunc(val, s.mask)
}

// maskBlockedValue applies one blocked_values pattern. Patterns without a
// capture group named redactGroupName keep masking the whole match. Patterns
// with one or more such groups mask every group named redact that took part
// in the match, and keep the rest of the match. A nested redact group whose
// span sits inside an already masked redact group is skipped so the outer
// span is replaced once. If none of those groups took part, the whole match
// is masked so a match is never masked less than it would be without the group.
func (s *redaction) maskBlockedValue(val string, bv blockedValue) string {
	if len(bv.redactGroups) == 0 {
		return bv.re.ReplaceAllStringFunc(val, s.mask)
	}
	matches := bv.re.FindAllStringSubmatchIndex(val, -1)
	if matches == nil {
		return val
	}
	var b strings.Builder
	b.Grow(len(val))
	last := 0
	for _, m := range matches {
		matched := false
		maskedStart, maskedEnd := -1, -1
		for _, g := range bv.redactGroups {
			start, end := m[2*g], m[2*g+1]
			if start < 0 {
				continue
			}
			matched = true
			if maskedStart >= 0 && start >= maskedStart && end <= maskedEnd {
				// Nested inside a redact group already written for this match.
				continue
			}
			b.WriteString(val[last:start])
			b.WriteString(s.mask(val[start:end]))
			last = end
			maskedStart, maskedEnd = start, end
		}
		if !matched {
			// No redact group took part in this match, for example the other
			// branch of an alternation: mask the whole match so that a match is
			// never masked less than it would be without the group.
			b.WriteString(val[last:m[0]])
			b.WriteString(s.mask(val[m[0]:m[1]]))
			last = m[1]
		}
	}
	b.WriteString(val[last:])
	return b.String()
}

func hashString(input string, hasher hash.Hash) string {
	hasher.Write([]byte(input))
	return hex.EncodeToString(hasher.Sum(nil))
}

func hashStringHMAC(input string, key configopaque.String, newHash func() hash.Hash) string {
	h := hmac.New(newHash, []byte(string(key)))
	h.Write([]byte(input))
	return hex.EncodeToString(h.Sum(nil))
}

// addMetaAttrs adds diagnostic information about the keys the processor acted
// on.
//
// accumulate distinguishes the two kinds of outcome the processor reports.
// Redacting a key or masking a value is an event a later pass cannot observe
// again -- the key is gone, and a whole-match masked value no longer matches
// the pattern that matched it -- so those outcomes add to whatever an upstream
// processor recorded. A blocked_values pattern with a redact group keeps the
// surrounding context, so a later pass can match again: with masking_string
// that second pass is a no-op and is not counted; with hash_function the hash
// is hashed again and counted again. Allowing or ignoring a key describes the
// record as it now stands, and every pass re-derives that in full from the
// same surviving attributes, so those outcomes replace the upstream value
// rather than doubling it.
func (s *redaction) addMetaAttrs(keys []string, attributes pcommon.Map, valuesAttr, countAttr string, accumulate bool) {
	count := int64(len(keys))
	if count == 0 {
		// An upstream value describes attributes this pass re-derived as an
		// empty set, so it no longer holds. Nothing to do for an accumulating
		// outcome, which only ever adds to what it finds.
		if !accumulate && s.summaryEnabled() {
			if valuesAttr != "" {
				attributes.Remove(valuesAttr)
			}
			attributes.Remove(countAttr)
		}
		return
	}

	// Record summary as span attributes, empty string for ignored items
	if s.config.Summary == debug && valuesAttr != "" {
		if accumulate {
			if existingVal, found := attributes.Get(valuesAttr); found && existingVal.Str() != "" {
				keys = append(keys, strings.Split(existingVal.Str(), attrValuesSeparator)...)
			}
		}
		sort.Strings(keys)
		attributes.PutStr(valuesAttr, strings.Join(keys, attrValuesSeparator))
	}
	if s.config.Summary == info || s.config.Summary == debug {
		if accumulate {
			if existingVal, found := attributes.Get(countAttr); found {
				count += existingVal.Int()
			}
		}
		attributes.PutInt(countAttr, count)
	}
}

func (s *redaction) processStringValueForAttribute(strVal, attributeKey, dbSystem string) string {
	for _, bv := range s.blockRegexList {
		if bv.re.MatchString(strVal) {
			strVal = s.maskBlockedValue(strVal, bv)
		}
	}

	if s.urlSanitizer != nil {
		strVal = s.urlSanitizer.SanitizeAttributeURL(strVal, attributeKey)
	}

	if s.dbObfuscator.HasObfuscators() {
		obfuscatedQuery, err := s.dbObfuscator.ObfuscateAttribute(strVal, attributeKey, dbSystem)
		if err != nil {
			return strVal
		}
		strVal = obfuscatedQuery
	}

	return strVal
}

func (s *redaction) processStringValueForLogBody(strVal string) string {
	// Mask any blocked values for the other attributes
	for _, bv := range s.blockRegexList {
		if bv.re.MatchString(strVal) {
			strVal = s.maskBlockedValue(strVal, bv)
		}
	}

	if s.urlSanitizer != nil {
		strVal = s.urlSanitizer.SanitizeURL(strVal)
	}

	if s.dbObfuscator.HasObfuscators() {
		obfuscatedQuery, err := s.dbObfuscator.Obfuscate(strVal)
		if err != nil {
			return strVal
		}
		strVal = obfuscatedQuery
	}

	return strVal
}

func (s *redaction) shouldMaskKey(k string) bool {
	// Mask any blocked keys for the other attributes
	for _, compiledRE := range s.blockKeyRegexList {
		if match := compiledRE.MatchString(k); match {
			return true
		}
	}
	return false
}

func (s *redaction) shouldAllowValue(strVal string) bool {
	// Allow any values matching the allowed list regex
	for _, compiledRE := range s.allowRegexList {
		if match := compiledRE.MatchString(strVal); match {
			return true
		}
	}
	return false
}

func (s *redaction) shouldIgnoreKey(k string) bool {
	if _, ignored := s.ignoreList[k]; ignored {
		return true
	}
	// Check if key matches any of the ignored key patterns
	for _, compiledRE := range s.ignoreKeyRegexList {
		if compiledRE.MatchString(k) {
			return true
		}
	}
	return false
}

func (s *redaction) shouldRedactKey(k string) bool {
	if !s.config.AllowAllKeys {
		if _, found := s.allowList[k]; !found {
			return true
		}
	}
	return false
}

func (s *redaction) sanitizeSpanName(span ptrace.Span, dbSystem string) {
	name := span.Name()

	if s.shouldAllowValue(name) {
		return
	}

	if s.shouldSanitizeSpanNameForURL() {
		if sanitized, ok := url.SanitizeSpanName(span, s.urlSanitizer); ok {
			applySpanName(span, name, sanitized)
			return
		}
	}

	if s.shouldSanitizeSpanNameForDB() {
		if sanitized, ok, err := db.SanitizeSpanName(span, dbSystem, s.dbObfuscator); err != nil {
			s.logger.Error("failed to obfuscate span name", zap.Error(err))
		} else if ok {
			applySpanName(span, name, sanitized)
		}
	}
}

func applySpanName(span ptrace.Span, original, candidate string) {
	if candidate == "" || candidate == "..." {
		return
	}
	if candidate != original {
		span.SetName(candidate)
	}
}

func (s *redaction) shouldSanitizeSpanNameForURL() bool {
	if s.urlSanitizer == nil {
		return false
	}

	if s.config.URLSanitization.SanitizeSpanName == nil {
		return true
	}
	return *s.config.URLSanitization.SanitizeSpanName
}

func (s *redaction) shouldSanitizeSpanNameForDB() bool {
	if !s.dbObfuscator.HasObfuscators() {
		return false
	}
	if s.config.DBSanitizer.SanitizeSpanName == nil {
		return true
	}
	return *s.config.DBSanitizer.SanitizeSpanName
}

const (
	debug                      = "debug"
	info                       = "info"
	redactionRedactedKeys      = "redaction.redacted.keys"
	redactionRedactedCount     = "redaction.redacted.count"
	redactionMaskedKeys        = "redaction.masked.keys"
	redactionMaskedCount       = "redaction.masked.count"
	redactionAllowedKeys       = "redaction.allowed.keys"
	redactionAllowedCount      = "redaction.allowed.count"
	redactionIgnoredCount      = "redaction.ignored.count"
	redactionBodyRedactedKeys  = "redaction.body.redacted.keys"
	redactionBodyRedactedCount = "redaction.body.redacted.count"
	redactionBodyMaskedKeys    = "redaction.body.masked.keys"
	redactionBodyMaskedCount   = "redaction.body.masked.count"
	redactionBodyAllowedKeys   = "redaction.body.allowed.keys"
	redactionBodyAllowedCount  = "redaction.body.allowed.count"
	redactionBodyIgnoredCount  = "redaction.body.ignored.count"
)

// summaryAttrs holds every attribute the processor writes to describe its own
// work. They are the processor's bookkeeping rather than user data, so they are
// exempt from the redaction rules: see processAttrs.
var summaryAttrs = map[string]struct{}{
	redactionRedactedKeys:      {},
	redactionRedactedCount:     {},
	redactionMaskedKeys:        {},
	redactionMaskedCount:       {},
	redactionAllowedKeys:       {},
	redactionAllowedCount:      {},
	redactionIgnoredCount:      {},
	redactionBodyRedactedKeys:  {},
	redactionBodyRedactedCount: {},
	redactionBodyMaskedKeys:    {},
	redactionBodyMaskedCount:   {},
	redactionBodyAllowedKeys:   {},
	redactionBodyAllowedCount:  {},
	redactionBodyIgnoredCount:  {},
}

// isSummaryAttr reports whether k is an attribute the processor writes to
// summarize its own changes.
func isSummaryAttr(k string) bool {
	_, found := summaryAttrs[k]
	return found
}

// summaryEnabled reports whether the processor emits summary attributes at all.
// Any value other than debug or info, including the empty default, is silent.
func (s *redaction) summaryEnabled() bool {
	return s.config.Summary == debug || s.config.Summary == info
}

// makeAllowList sets up a lookup table of allowed span attribute keys
//
// The summary attributes the processor writes are deliberately absent: this
// list is also consulted for keys inside a log body, where those names carry
// user data rather than a summary. processAttrs exempts them instead, so they
// survive re-entry without giving a body key a free pass.
func makeAllowList(c *Config) map[string]string {
	allowList := make(map[string]string, len(c.AllowedKeys))
	for _, key := range c.AllowedKeys {
		allowList[key] = key
	}
	return allowList
}

func makeIgnoreList(c *Config) map[string]string {
	ignoreList := make(map[string]string, len(c.IgnoredKeys))
	for _, key := range c.IgnoredKeys {
		ignoreList[key] = key
	}
	return ignoreList
}

// makeRegexList precompiles all the regex patterns in the defined list,
// preserving the order in which they are listed in the configuration
func makeRegexList(_ context.Context, valuesList []string) ([]*regexp.Regexp, error) {
	regexList := make([]*regexp.Regexp, 0, len(valuesList))
	for _, pattern := range valuesList {
		re, err := regexp.Compile(pattern)
		if err != nil {
			// TODO: Placeholder for an error metric in the next PR
			return nil, fmt.Errorf("error compiling regex in list: %w", err)
		}
		regexList = append(regexList, re)
	}
	return regexList, nil
}

// makeBlockedValues compiles blocked_values patterns and records every capture
// group named redactGroupName from the compiled regex. A redact group inside a
// repetition is rejected, matching Config.Validate.
func makeBlockedValues(patterns []string) ([]blockedValue, error) {
	blockRegexList := make([]blockedValue, 0, len(patterns))
	for _, pattern := range patterns {
		re, err := regexp.Compile(pattern)
		if err != nil {
			// TODO: Placeholder for an error metric in the next PR
			return nil, fmt.Errorf("error compiling regex in list: %w", err)
		}
		if err := parseRedactGroups(pattern); err != nil {
			return nil, err
		}
		blockRegexList = append(blockRegexList, blockedValue{re: re, redactGroups: redactGroupIndexes(re)})
	}
	return blockRegexList, nil
}

// redactGroupIndexes returns the indexes of every capture group named
// redactGroupName. Unlike SubexpIndex, this keeps every group that shares the
// name, not only the first.
func redactGroupIndexes(re *regexp.Regexp) []int {
	var groups []int
	for i, name := range re.SubexpNames() {
		if name == redactGroupName {
			groups = append(groups, i)
		}
	}
	return groups
}
