// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package pmetricassert // import "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/pdatatest/pmetricassert"

import (
	"errors"
	"fmt"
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

	for _, er := range expected.Resources {
		idx := findMatchingAttributes(er.AttributeMatchers, er.AttributeMode, matched, len(actual.Resources), func(i int) map[string]any {
			return actual.Resources[i].Attributes
		})
		if idx < 0 {
			errs = append(errs, fmt.Errorf("missing expected resource: %v", er.Attributes))
			continue
		}
		matched[idx] = true
		if err := compareResource(er, actual.Resources[idx]); err != nil {
			errs = append(errs, fmt.Errorf("resource %v: %w", er.Attributes, err))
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

	for _, es := range expected.Scopes {
		idx := findMatchingScope(es, matched, actual.Scopes)
		if idx < 0 {
			errs = append(errs, fmt.Errorf("missing expected scope %s", scopeIdentityString(es)))
			continue
		}
		matched[idx] = true
		if err := compareScope(es, actual.Scopes[idx]); err != nil {
			errs = append(errs, fmt.Errorf("scope %s: %w", scopeIdentityString(es), err))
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

// findMatchingScope returns the first unmatched index whose scope satisfies the
// expected name and version matcher, or -1 if none do.
func findMatchingScope(expected scopeAssertion, matched []bool, actual []scopeSnapshot) int {
	for i := range actual {
		if matched[i] {
			continue
		}

		if expected.Name == actual[i].Name &&
			matchVersion(expected.Version, actual[i].Version) == nil {
			return i
		}
	}
	return -1
}

func matchVersion(m scalarMatcher, actual string) error {
	// An empty scope version is an absent one.
	if m.op == opExists && actual == "" {
		return m.missing()
	}
	return m.match(actual)
}

func scopeIdentityString(s scopeAssertion) string {
	return fmt.Sprintf("name=%q version=%s", s.Name, versionMatcherString(s.Version))
}

func versionMatcherString(m scalarMatcher) string {
	switch m.op {
	case opExists:
		return "<exists>"
	case opRegex:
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

	for i := range expected {
		edp := &expected[i]
		idx := findMatchingAttributes(edp.AttributeMatchers, edp.AttributeMode, matched, len(actual), func(k int) map[string]any {
			return actual[k].Attributes
		})
		if idx < 0 {
			missing = append(missing, canonKey(edp.Attributes))
			continue
		}
		matched[idx] = true

		if err := compareDatapointValues(*edp, actual[idx]); err != nil {
			valErrs = append(valErrs, fmt.Errorf("datapoint %s: %w", canonKey(edp.Attributes), err))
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

func compareDatapointValues(expected datapointAssertion, actual datapointSnapshot) error {
	var errs []error
	errs = append(errs, matchValue(expected.IntValue, actual.IntValue)...)
	errs = append(errs, matchValue(expected.DoubleValue, actual.DoubleValue)...)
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

// matchValue applies every matcher of one datapoint value field.
func matchValue[T int64 | float64](matchers []scalarMatcher, actual *T) []error {
	var errs []error
	for _, m := range matchers {
		var err error
		switch {
		case actual != nil:
			err = m.match(*actual)
		case m.op == opExact || m.op == opPrecision:
			err = fmt.Errorf("missing expected %s", m.subject)
		default:
			err = m.missing()
		}
		if err != nil {
			errs = append(errs, err)
		}
	}
	return errs
}

// findMatchingAttributes returns the first unmatched index whose attributes
// satisfy the expected attribute map, or -1 if none do.
func findMatchingAttributes(expected []attributeMatcher, mode attributeMode, matched []bool, n int, attrsAt func(int) map[string]any) int {
	for i := range n {
		if matched[i] {
			continue
		}
		if compareAttributes(expected, attrsAt(i), mode) == nil {
			return i
		}
	}
	return -1
}

func compareAttributes(expected []attributeMatcher, actual map[string]any, mode attributeMode) error {
	var errs []error
	for _, m := range expected {
		actualValue, ok := actual[m.key]
		if !ok {
			errs = append(errs, m.missing())
			continue
		}
		if err := m.match(actualValue); err != nil {
			errs = append(errs, err)
		}
	}
	// In include mode, extra actual attributes are allowed.
	if mode != attributeModeInclude {
		for key := range actual {
			_, ok := slices.BinarySearchFunc(expected, key, func(m attributeMatcher, key string) int {
				return strings.Compare(m.key, key)
			})
			if !ok {
				errs = append(errs, fmt.Errorf("unexpected attribute %q", key))
			}
		}
	}
	return errors.Join(errs...)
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
