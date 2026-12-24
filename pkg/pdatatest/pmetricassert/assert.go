// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package pmetricassert // import "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/pdatatest/pmetricassert"

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"sort"
	"strings"

	"go.opentelemetry.io/collector/pdata/pmetric"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/pdatatest/pmetrictest"
)

// AssertMetrics compares actual against the assertion file at expectedPath.
//
// The comparison is order-insensitive across resources, scopes, metrics, and
// datapoints. Resource attributes, scope identity, metric metadata, and
// datapoint attribute permutations must match exactly. Values, timestamps,
// and exemplars are ignored.
//
// actual must pass pmetrictest.ValidateMetrics; a semantic error fails the assertion.
func AssertMetrics(expectedPath string, actual pmetric.Metrics) error {
	if err := pmetrictest.ValidateMetrics(actual); err != nil {
		return fmt.Errorf("invalid actual metrics: %w", err)
	}
	expected, err := readDocument(expectedPath)
	if err != nil {
		return err
	}
	return compareDocument(expected, normalize(actual))
}

func compareDocument(expected *document, actual *snapshot) error {
	var errs []error
	if err := expected.ResourcesMatch.count.check("resources", len(actual.Resources)); err != nil {
		errs = append(errs, err)
	}
	matched := make([]bool, len(actual.Resources))
	pairs, diffs := pairItems(len(expected.Resources), len(actual.Resources),
		func(e int) bool {
			return plainAttributes(expected.Resources[e].Attributes, expected.Resources[e].AttributeMode)
		},
		func(e, a int) bool {
			return compareAttributes(expected.Resources[e].Attributes, actual.Resources[a].Attributes, expected.Resources[e].AttributeMode) == nil
		},
		func(e, a int) error { return compareResource(expected.Resources[e], actual.Resources[a]) })

	for e, er := range expected.Resources {
		idx := pairs[e]
		if idx < 0 {
			errs = append(errs, fmt.Errorf("missing expected resource: %v", er.Attributes))
			continue
		}
		matched[idx] = true
		if diffs[e] != nil {
			errs = append(errs, fmt.Errorf("resource %v: %w", er.Attributes, diffs[e]))
		}
	}
	// Under /include, actual resources with no expected counterpart are allowed.
	if expected.ResourcesMatch.mode == collectionModeExact {
		for i, ar := range actual.Resources {
			if !matched[i] {
				errs = append(errs, fmt.Errorf("unexpected resource: %v", ar.Attributes))
			}
		}
	}
	return errors.Join(errs...)
}

func compareResource(expected resourceAssertion, actual resourceSnapshot) error {
	var errs []error
	if err := expected.ScopesMatch.count.check("scopes", len(actual.Scopes)); err != nil {
		errs = append(errs, err)
	}
	matched := make([]bool, len(actual.Scopes))
	pairs, diffs := pairItems(len(expected.Scopes), len(actual.Scopes),
		func(e int) bool { return expected.Scopes[e].Version.op == matchExact },
		func(e, a int) bool {
			return expected.Scopes[e].Name == actual.Scopes[a].Name &&
				matchVersion(expected.Scopes[e].Version, actual.Scopes[a].Version) == nil
		},
		func(e, a int) error { return compareScope(expected.Scopes[e], actual.Scopes[a]) })

	for e, es := range expected.Scopes {
		idx := pairs[e]
		if idx < 0 {
			errs = append(errs, fmt.Errorf("missing expected scope %s", scopeIdentityString(es)))
			continue
		}
		matched[idx] = true
		if diffs[e] != nil {
			errs = append(errs, fmt.Errorf("scope %s: %w", scopeIdentityString(es), diffs[e]))
		}
	}
	if expected.ScopesMatch.mode == collectionModeExact {
		for i, as := range actual.Scopes {
			if !matched[i] {
				errs = append(errs, fmt.Errorf("unexpected scope name=%q version=%q", as.Name, as.Version))
			}
		}
	}
	return errors.Join(errs...)
}

func matchVersion(m versionMatcher, actual string) error {
	switch m.op {
	case matchExists:
		if actual == "" {
			return errors.New("required by /exists but not present")
		}
		return nil
	case matchRegex:
		re, err := regexp.Compile("^(?:" + m.value + ")$")
		if err != nil {
			return fmt.Errorf("/regex has invalid pattern %q: %w", m.value, err)
		}
		if !re.MatchString(actual) {
			return fmt.Errorf("value %q does not match regex %q", actual, m.value)
		}
		return nil
	default: // matchExact
		if actual != m.value {
			return fmt.Errorf("expected %q, got %q", m.value, actual)
		}
		return nil
	}
}

func scopeIdentityString(s scopeAssertion) string {
	return fmt.Sprintf("name=%q version=%s", s.Name, versionMatcherString(s.Version))
}

func versionMatcherString(m versionMatcher) string {
	switch m.op {
	case matchExists:
		return "<exists>"
	case matchRegex:
		return fmt.Sprintf("/regex %q", m.value)
	default:
		return fmt.Sprintf("%q", m.value)
	}
}

func compareScope(expected scopeAssertion, actual scopeSnapshot) error {
	var errs []error
	if err := expected.MetricsMatch.count.check("metrics", len(actual.Metrics)); err != nil {
		errs = append(errs, err)
	}
	expMetrics := indexByName(expected.Metrics, func(m metricAssertion) string { return m.Name })
	actMetrics := indexByName(actual.Metrics, func(m metricSnapshot) string { return m.Name })

	for name := range expMetrics {
		em := expMetrics[name]
		am, ok := actMetrics[name]
		if !ok {
			errs = append(errs, fmt.Errorf("missing expected metric %q", name))
			continue
		}
		if err := compareMetric(em, am); err != nil {
			errs = append(errs, fmt.Errorf("metric %q: %w", name, err))
		}
	}
	if expected.MetricsMatch.mode == collectionModeExact {
		for name := range actMetrics {
			if _, ok := expMetrics[name]; !ok {
				errs = append(errs, fmt.Errorf("unexpected metric %q", name))
			}
		}
	}
	return errors.Join(errs...)
}

func indexByName[T any](items []T, name func(T) string) map[string]T {
	out := make(map[string]T, len(items))
	for i := range items {
		out[name(items[i])] = items[i]
	}
	return out
}

func compareMetric(expected metricAssertion, actual metricSnapshot) error {
	var errs []error
	if expected.Type != actual.Type {
		errs = append(errs, fmt.Errorf("type mismatch: expected %q, got %q", expected.Type, actual.Type))
	}
	if expected.Unit != actual.Unit {
		errs = append(errs, fmt.Errorf("unit mismatch: expected %q, got %q", expected.Unit, actual.Unit))
	}
	if expected.Temporality != actual.Temporality {
		errs = append(errs, fmt.Errorf("temporality mismatch: expected %q, got %q", expected.Temporality, actual.Temporality))
	}
	if !boolPtrEqual(expected.Monotonic, actual.Monotonic) {
		errs = append(errs, fmt.Errorf("monotonic mismatch: expected %v, got %v",
			boolPtrString(expected.Monotonic), boolPtrString(actual.Monotonic)))
	}
	if err := expected.DatapointsMatch.count.check("datapoints", len(actual.Datapoints)); err != nil {
		errs = append(errs, err)
	}
	if err := compareDatapoints(expected.Datapoints, expected.DatapointsMatch.mode, actual.Datapoints); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

func compareDatapoints(expected []datapointAssertion, mode collectionMode, actual []datapointSnapshot) error {
	matched := make([]bool, len(actual))
	var missing, unexpected []string
	var valErrs []error
	pairs, diffs := pairItems(len(expected), len(actual),
		func(e int) bool { return plainAttributes(expected[e].Attributes, expected[e].AttributeMode) },
		func(e, a int) bool {
			return compareAttributes(expected[e].Attributes, actual[a].Attributes, expected[e].AttributeMode) == nil
		},
		func(e, a int) error { return compareDatapointValues(expected[e], actual[a]) })

	for i := range expected {
		edp := &expected[i]
		idx := pairs[i]
		if idx < 0 {
			missing = append(missing, canonKey(edp.Attributes))
			continue
		}
		matched[idx] = true

		if diffs[i] != nil {
			valErrs = append(valErrs, fmt.Errorf("datapoint %s: %w", canonKey(edp.Attributes), diffs[i]))
		}
	}
	if mode == collectionModeExact {
		for i := range actual {
			if !matched[i] {
				unexpected = append(unexpected, canonKey(actual[i].Attributes))
			}
		}
	}
	if len(missing) == 0 && len(unexpected) == 0 && len(valErrs) == 0 {
		return nil
	}
	var errs []error
	errs = append(errs, valErrs...)
	sort.Strings(missing)
	sort.Strings(unexpected)
	for _, k := range missing {
		errs = append(errs, fmt.Errorf("missing datapoint with attributes %s", k))
	}
	for _, k := range unexpected {
		errs = append(errs, fmt.Errorf("unexpected datapoint with attributes %s", k))
	}
	return errors.Join(errs...)
}

// roundTo matches how pmetrictest's IgnoreMetricFloatPrecision rounds.
func roundTo(v float64, n int) float64 {
	factor := math.Pow(10, float64(n))
	return math.Round(v*factor) / factor
}

func compareDatapointValues(expected datapointAssertion, actual datapointSnapshot) error {
	var errs []error
	if expected.IntValue != nil {
		if actual.IntValue == nil {
			errs = append(errs, errors.New("missing expected int_value"))
		} else if *expected.IntValue != *actual.IntValue {
			errs = append(errs, fmt.Errorf("int_value mismatch: expected %v, got %v", *expected.IntValue, *actual.IntValue))
		}
	}
	if expected.DoubleValue != nil {
		switch {
		case actual.DoubleValue == nil:
			errs = append(errs, errors.New("missing expected double_value"))
		case expected.DoublePrecision != nil:
			digits := *expected.DoublePrecision
			if roundTo(*expected.DoubleValue, digits) != roundTo(*actual.DoubleValue, digits) {
				errs = append(errs, fmt.Errorf("double_value mismatch at %d decimal places: expected %v, got %v", digits, *expected.DoubleValue, *actual.DoubleValue))
			}
		case *expected.DoubleValue != *actual.DoubleValue:
			errs = append(errs, fmt.Errorf("double_value mismatch: expected %v, got %v", *expected.DoubleValue, *actual.DoubleValue))
		}
	}
	if err := compareValueConstraints(expected.valueConstraints, actual); err != nil {
		errs = append(errs, err)
	}
	if expected.Count != nil {
		if actual.Count == nil {
			errs = append(errs, errors.New("missing expected count"))
		} else if *expected.Count != *actual.Count {
			errs = append(errs, fmt.Errorf("count mismatch: expected %v, got %v", *expected.Count, *actual.Count))
		}
	}
	if expected.Sum != nil {
		if actual.Sum == nil {
			errs = append(errs, errors.New("missing expected sum"))
		} else if *expected.Sum != *actual.Sum {
			errs = append(errs, fmt.Errorf("sum mismatch: expected %v, got %v", *expected.Sum, *actual.Sum))
		}
	}
	if expected.Min != nil {
		if actual.Min == nil {
			errs = append(errs, errors.New("missing expected min"))
		} else if *expected.Min != *actual.Min {
			errs = append(errs, fmt.Errorf("min mismatch: expected %v, got %v", *expected.Min, *actual.Min))
		}
	}
	if expected.Max != nil {
		if actual.Max == nil {
			errs = append(errs, errors.New("missing expected max"))
		} else if *expected.Max != *actual.Max {
			errs = append(errs, fmt.Errorf("max mismatch: expected %v, got %v", *expected.Max, *actual.Max))
		}
	}
	if expected.ExplicitBounds != nil {
		if actual.ExplicitBounds == nil {
			errs = append(errs, errors.New("missing expected explicit_bounds"))
		} else if !slices.Equal(*expected.ExplicitBounds, *actual.ExplicitBounds) {
			errs = append(errs, fmt.Errorf("explicit_bounds mismatch: expected %v, got %v", *expected.ExplicitBounds, *actual.ExplicitBounds))
		}
	}
	if expected.BucketCounts != nil {
		if actual.BucketCounts == nil {
			errs = append(errs, errors.New("missing expected bucket_counts"))
		} else if !slices.Equal(expected.BucketCounts, actual.BucketCounts) {
			errs = append(errs, fmt.Errorf("bucket_counts mismatch: expected %v, got %v", expected.BucketCounts, actual.BucketCounts))
		}
	}
	return errors.Join(errs...)
}

// compareValueConstraints evaluates the /gt, /gte, /lt, /lte assertions parsed
// from int_value/<op> and double_value/<op> keys against the actual datapoint
// value.
func compareValueConstraints(constraints []numericValueConstraint, actual datapointSnapshot) error {
	var errs []error
	for _, c := range constraints {
		switch c.field {
		case "int_value":
			if actual.IntValue == nil {
				errs = append(errs, fmt.Errorf("missing int_value required by /%s", c.op))
				continue
			}
			if err := compareNumericOp("int_value", c.op, c.operand, *actual.IntValue); err != nil {
				errs = append(errs, err)
			}
		case "double_value":
			if actual.DoubleValue == nil {
				errs = append(errs, fmt.Errorf("missing double_value required by /%s", c.op))
				continue
			}
			if err := compareNumericOp("double_value", c.op, c.operand, *actual.DoubleValue); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

// plainAttributes reports whether an expected attribute map can match only one actual item: exact, with no operators.
func plainAttributes(expected map[string]any, mode attributeMode) bool {
	if mode != attributeModeExact {
		return false
	}
	for key := range expected {
		if strings.HasSuffix(key, "/exists") || strings.HasSuffix(key, "/regex") {
			return false
		}
		if _, _, numeric := cutNumericAttributeKey(key); numeric {
			return false
		}
	}
	return true
}

func compareAttributes(expected, actual map[string]any, mode attributeMode) error {
	var errs []error
	seen := make(map[string]struct{}, len(expected))
	for rawKey, expectedValue := range expected {
		if key, ok := strings.CutSuffix(rawKey, "/exists"); ok {
			seen[key] = struct{}{}
			if expectedValue != true {
				errs = append(errs, fmt.Errorf("attribute %q/exists must be true (the only supported value)", key))
				continue
			}
			if _, exists := actual[key]; !exists {
				errs = append(errs, fmt.Errorf("missing attribute %q required by /exists", key))
			}
			continue
		}
		if key, ok := strings.CutSuffix(rawKey, "/regex"); ok {
			seen[key] = struct{}{}
			actualValue, exists := actual[key]
			if !exists {
				errs = append(errs, fmt.Errorf("missing attribute %q required by /regex", key))
				continue
			}
			if err := compareRegexAttribute(key, expectedValue, actualValue); err != nil {
				errs = append(errs, err)
			}
			continue
		}
		if key, op, ok := cutNumericAttributeKey(rawKey); ok {
			seen[key] = struct{}{}
			actualValue, exists := actual[key]
			if !exists {
				errs = append(errs, fmt.Errorf("missing attribute %q required by /%s", key, op))
				continue
			}
			if err := compareNumericOp(fmt.Sprintf("attribute %q", key), op, expectedValue, actualValue); err != nil {
				errs = append(errs, err)
			}
			continue
		}
		// An unrecognized operator suffix falls through to exact matching on
		// the literal key: attribute keys may legitimately contain '/' (e.g.
		// app.kubernetes.io/name), and a mistyped operator still fails loudly
		// via the resulting missing/unexpected attribute mismatch.
		seen[rawKey] = struct{}{}
		actualValue, ok := actual[rawKey]
		if !ok {
			errs = append(errs, fmt.Errorf("missing attribute %q", rawKey))
			continue
		}
		if canonKey(expectedValue) != canonKey(actualValue) {
			errs = append(errs, fmt.Errorf("attribute %q mismatch: expected %v, got %v", rawKey, expectedValue, actualValue))
		}
	}
	// In include mode, extra actual attributes are allowed.
	if mode != attributeModeInclude {
		for key := range actual {
			if _, ok := seen[key]; !ok {
				errs = append(errs, fmt.Errorf("unexpected attribute %q", key))
			}
		}
	}
	return errors.Join(errs...)
}

// cutNumericAttributeKey splits an attribute key of the form `<key>/<op>`
// where <op> is a numeric comparison operator, returning the bare key and the
// operator. It reports ok=false for keys without a recognized numeric suffix.
func cutNumericAttributeKey(rawKey string) (key, op string, ok bool) {
	idx := strings.LastIndexByte(rawKey, '/')
	if idx < 0 {
		return "", "", false
	}
	suffix := rawKey[idx+1:]
	if !isNumericOperator(suffix) {
		return "", "", false
	}
	return rawKey[:idx], suffix, true
}

func compareRegexAttribute(key string, expectedValue, actualValue any) error {
	matcher, err := newAttributeRegexMatcher(key, expectedValue)
	if err != nil {
		return err
	}
	return matcher.validate(key, actualValue)
}

func isNumericOperator(op string) bool {
	switch op {
	case "gt", "gte", "lt", "lte":
		return true
	}
	return false
}

// compareNumericOp evaluates a /gt, /gte, /lt, or /lte comparison of the actual
// value against the expected operand. Both values must be numeric. Integers are
// compared exactly; otherwise the comparison falls back to float64.
func compareNumericOp(keyStr, op string, expectedValue, actualValue any) error {
	expInt, expIsInt := toInt64(expectedValue)
	actInt, actIsInt := toInt64(actualValue)

	if expIsInt && actIsInt {
		if numericOpHolds(op, actInt > expInt, actInt >= expInt, actInt < expInt, actInt <= expInt) {
			return nil
		}
		if !isNumericOperator(op) {
			return fmt.Errorf("unsupported operator /%s for %s", op, keyStr)
		}
		return fmt.Errorf("%s %v is not %s %v", keyStr, actualValue, opToSymbol(op), expectedValue)
	}

	expFloat, expIsFloat := toFloat64(expectedValue)
	actFloat, actIsFloat := toFloat64(actualValue)

	if !expIsFloat {
		return fmt.Errorf("%s/%s must be a numeric value", keyStr, op)
	}
	if !actIsFloat {
		return fmt.Errorf("%s must be a numeric value to match /%s (got %T)", keyStr, op, actualValue)
	}
	if !isNumericOperator(op) {
		return fmt.Errorf("unsupported operator /%s for %s", op, keyStr)
	}
	if numericOpHolds(op, actFloat > expFloat, actFloat >= expFloat, actFloat < expFloat, actFloat <= expFloat) {
		return nil
	}
	return fmt.Errorf("%s %v is not %s %v", keyStr, actualValue, opToSymbol(op), expectedValue)
}

func numericOpHolds(op string, gt, gte, lt, lte bool) bool {
	switch op {
	case "gt":
		return gt
	case "gte":
		return gte
	case "lt":
		return lt
	case "lte":
		return lte
	}
	return false
}

func opToSymbol(op string) string {
	switch op {
	case "gt":
		return ">"
	case "gte":
		return ">="
	case "lt":
		return "<"
	case "lte":
		return "<="
	}
	return op
}

func toFloat64(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case float32:
		return float64(x), true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case uint64:
		return float64(x), true
	default:
		return 0, false
	}
}

func toInt64(v any) (int64, bool) {
	switch x := v.(type) {
	case int:
		return int64(x), true
	case int64:
		return x, true
	case uint64:
		return int64(x), true
	case float64:
		if float64(int64(x)) == x {
			return int64(x), true
		}
	}
	return 0, false
}

func boolPtrEqual(a, b *bool) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func boolPtrString(p *bool) string {
	if p == nil {
		return "<unset>"
	}
	return fmt.Sprintf("%v", *p)
}
