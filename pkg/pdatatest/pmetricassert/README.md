# pmetricassert

`pmetricassert` provides an MTS-focused assertion framework for `pmetric.Metrics`,
based on an editable YAML snapshot describing what the test cares about: metric
identity and the set of datapoint attribute permutations.

It is an alternative to `pmetrictest.CompareMetrics`. Use whichever fits the
test:

| Concern                                       | Use                            |
|-----------------------------------------------|--------------------------------|
| "These metrics, with these attribute permutations, are produced." | `pmetricassert.AssertMetrics` |
| "The full pdata tree (including values, timestamps, descriptions, exemplars) matches byte-for-byte." | `pmetrictest.CompareMetrics`  |

The trade-off mirrors the proposal in
[#48079](https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/48079):
`CompareMetrics` starts from a full pdata tree and lets the test opt out of
volatile fields; `pmetricassert` starts from identity and lets the test opt in
to additional fields.

## What is asserted

By default the YAML snapshot pins:

- resource attributes,
- scope name and version,
- metric name, type, unit, temporality, monotonicity,
- the set of datapoint attribute permutations (the MTS identity).

The following are ignored:

- datapoint values, timestamps, start timestamps,
- exemplars, metric descriptions,
- the order of resources, scopes, metrics, and datapoints.

`AssertMetrics` first runs `pmetrictest.ValidateMetrics` on the actual metrics
and fails on a semantic error before comparing anything. For example, it
rejects two datapoints of one metric with the same attributes, more than one
`ResourceMetrics`, `ScopeMetrics`, or `Metric` entry with the same identity,
and an empty container. See `ValidateMetrics` for the full list of checks.

Use `IncludeValues()` to write supported datapoint values, or
`IncludeHistogramExplicitBounds()` to write histogram bounds without other
histogram values.

Use `WithAttributeExists()` and `WithAttributeRegex()` to generate matchers for
volatile resource or datapoint attributes:

```go
pmetricassert.WriteAssertionFile(t, expectedFile, actualMetrics,
    pmetricassert.WithAttributeExists("service.instance.id"),
    pmetricassert.WithAttributeRegex(map[string]string{
        "host.name": `worker-[0-9]+`,
    }),
)
```

The options apply wherever the selected keys occur in resource or datapoint
attributes. Regex patterns use full-string matching, and snapshot generation
fails if an encountered value does not match its pattern.

`WriteAssertionFile` expects semantically valid metrics. It normalizes valid
metrics into an assertion snapshot; it is not a validator for producer output.

## Typical usage

```go
func TestScraper(t *testing.T) {
    actualMetrics, err := scraper.scrape(t.Context())
    require.NoError(t, err)

    expectedFile := filepath.Join("testdata", "scraper", "metrics.assert.yaml")
    // To regenerate: uncomment, run the test once, re-comment.
    // require.NoError(t, pmetricassert.WriteAssertionFile(t, expectedFile, actualMetrics))

    require.NoError(t, pmetricassert.AssertMetrics(expectedFile, actualMetrics))
}
```

## YAML schema

```yaml
version: 1
signal: metrics
resources:
  - attributes:
      service.name: svc
    scopes:
      - name: github.com/example/receiver
        version: v0.0.1
        metrics:
          - name: svc.active
            type: gauge
            unit: "1"
          - name: svc.requests
            type: sum
            unit: "{requests}"
            temporality: cumulative
            monotonic: true
            datapoints:
              - attributes:
                  method: GET
              - attributes:
                  method: POST
```

The schema is validated when the file is read. An unknown key or operator
suffix on the document, a resource, a scope, a metric, or a datapoint (for
example a misspelled `metrics/cuont`) is a schema error, as is an invalid
operator argument. Attribute maps are the exception: attribute keys are
arbitrary and may contain `/`, so a key with an unrecognized suffix, such as
`app.kubernetes.io/name`, is a literal attribute key.

### Attribute presence matcher

Attribute keys can use the `/exists: true` suffix when the attribute must be
present but its value is volatile:

```yaml
attributes:
  service.name: svc
  service.instance.id/exists: true
```

The attribute map remains exact: unexpected attributes still fail the
assertion, so omitting a key is the way to assert that it must not appear.
`/exists: true` is the only supported value; any other value is a schema
error.

### Attribute include matcher

Use `attributes/include` instead of `attributes` when you want to assert a
subset of the attribute map. Every expected key must be present and match, but
additional actual keys are allowed:

```yaml
attributes/include:
  service.name: app
  service.instance.id/exists: true
```

This is useful when the environment or component configuration adds extra
attributes that the test does not care about. `/exists` can be combined with
`/include`.

`attributes/include` may be applied to both resource attributes and datapoint
attributes. Specifying both `attributes` and `attributes/include` on the same
element is an error.

### Attribute regex matcher

Attribute keys can use the `/regex` suffix when the attribute value is a
volatile string that must match a regular expression. The regular expression
must match the full attribute value:

```yaml
attributes:
  http.url/regex: 'http://127\.0\.0\.1:[0-9]+'
```

Regex matchers are supported for resource attributes and datapoint attributes.
The attribute map remains exact: unexpected attributes still fail the
assertion. A pattern that is not a string or does not compile is a schema
error.

Use at most one of `key:`, `key/exists:`, or `key/regex:` for the same
attribute in one map; specifying more than one is a schema error.

### Scope version matchers

The scope `version` field accepts the same `/exists` and `/regex` operators as
attributes, the assertion-file equivalent of `pmetrictest.IgnoreScopeVersion`.
The scope `name` is always matched exactly.

```yaml
scopes:
  - name: github.com/example/receiver
    version/exists: true               # present, any value
  - name: github.com/example/other
    version/regex: 'v[0-9]+\.[0-9]+\.[0-9]+'  # full-string match
```

Use at most one of `version:`, `version/exists:`, or `version/regex:` per
scope. `version/exists` accepts only `true`; any other value is a schema
error.

### Numeric comparison matchers

Datapoint value keys and attribute keys can use the `/gt`, `/gte`, `/lt`, and
`/lte` suffixes when a numeric value is meaningful but not exact, such as
durations and other runtime-dependent measurements. Operators can be combined
on the same key to assert a range.

Datapoint value operators attach to the typed value fields — `int_value/<op>`
for integer datapoints and `double_value/<op>` for double datapoints, matching
the `int_value:`/`double_value:` keys used for exact assertions:

```yaml
datapoints:
  - attributes:
      method: GET
    int_value/gte: 0
    int_value/lt: 1000
  - attributes:
      operation: flush
    double_value/gt: 0
```

Attribute operators apply to resource attributes and datapoint attributes:

```yaml
attributes:
  queue.depth/gte: 1
```

The expected and actual values must both be numeric. Integers are compared
exactly; other numeric values fall back to a float64 comparison. A non-numeric
expected value is a schema error, and so is combining a numeric operator with
`key:`, `key/exists:`, or `key/regex:` for the same attribute.

An unrecognized operator suffix on a `int_value`/`double_value` key is rejected
when the assertion file is read. On attribute keys, a key with an unrecognized
suffix is matched exactly as a literal key, because attribute keys may
legitimately contain `/` (e.g. `app.kubernetes.io/name`); a mistyped operator
therefore fails the assertion as a missing attribute.

### Datapoint value precision matcher

A `double_value` key can use the `/precision<n>` suffix when the value is a
float whose trailing digits are not stable. Both sides are rounded to `n`
decimal places before they are compared, matching `pmetrictest`'s
`IgnoreMetricFloatPrecision`:

```yaml
datapoints:
  - attributes:
      state: user
    double_value/precision3: 1.235
```

`n` must be between 0 and 15; beyond that a `float64` cannot distinguish the
values. Use at most one of `double_value:` or `double_value/precision<n>:` per
datapoint. The operator applies only to `double_value`, since integer values
have no float precision to ignore.

### Collection include matcher

`resources`, `scopes`, `metrics`, and `datapoints` are matched exactly by
default: an actual item with no expected counterpart fails the assertion. Add
the `/include` suffix to assert that the listed items are present while
tolerating additional ones:

```yaml
version: 1
signal: metrics
resources/include:
  - attributes/include:
      k8s.node.name: node-1
    scopes/include:
      - name: github.com/example/receiver
        version/exists: true
        metrics/include:
          - name: container.cpu.usage
            type: sum
```

This is the assertion-file equivalent of asserting that a payload contains the
metrics a test cares about, without pinning the rest of the inventory. Each
collection chooses its own mode, so an exact collection can be nested inside an
`/include` one — the example above still pins nothing about the other metrics,
but replacing `metrics/include` with `metrics` would require the listed
metrics to be the only ones present.

The items that `/include` does list are validated in full: metric type, unit,
temporality, monotonicity, and datapoint values are compared exactly as they
are in an exact collection.

Within an item matched by `/include`, an omitted nested collection asserts
nothing about it. In the example above the metric does not list `datapoints:`,
so `container.cpu.usage` only has to be present with the expected identity —
its datapoints are not constrained, which is what makes the operator useful for
multi-series metrics. Listing `datapoints:` (or `datapoints/include:`)
restores the constraint.

Use at most one of `<collection>:` and `<collection>/include:` per element;
specifying both is a schema error. `WriteAssertionFile` always emits the
default exact form.

### Collection count matcher

The `/count` suffix asserts how many items a collection has, without naming
them. It takes a mapping with `exact`, or with `min` and/or `max`, where the
bounds are inclusive. `exact` cannot be combined with the other two:

```yaml
version: 1
signal: metrics
resources/count:
  min: 1
```

`/count` composes with `/include`, so a test can pin the items it cares about
and still assert the size of the whole collection:

```yaml
metrics/include:
  - name: container.cpu.usage
    type: sum
metrics/count:
  min: 3
```

A collection that is only given a `/count` asserts nothing about which items
are present, so unlisted items are not reported as unexpected. This also means
the single empty-attribute datapoint shorthand does not apply to a metric whose
`datapoints` are only counted:

```yaml
- name: k8s.node.network.io
  type: sum
  datapoints/count:
    min: 2
```

Pairing `/count` with an exact `<collection>:` list is a schema error, because
an exact collection already fixes its size. `WriteAssertionFile` never emits
`/count`.

### Shorthand: single empty-attribute datapoint

A metric with exactly one datapoint that has no attributes can omit
`datapoints:` entirely. The two forms are equivalent:

```yaml
- name: svc.active
  type: gauge
  unit: "1"
```

```yaml
- name: svc.active
  type: gauge
  unit: "1"
  datapoints:
    - {}
```

This matters because most single-series metrics (counters, current-value
gauges) fall into this shape, and dropping the `datapoints:` key keeps the
common case readable. The shorthand relies on the invariant that a `Metric`
must contain at least one datapoint; see
[#48106](https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/48106).

The shorthand applies to metrics in an exact collection only. A metric matched
by `metrics/include` that omits `datapoints:` asserts nothing about its
datapoints rather than pinning it to a single attribute-less one.

## Roadmap

This is the identity-only subset of the grammar in #48079. Operator-suffix
extensions beyond attribute `/exists`/`/regex`, `attributes/include`, scope
`version` `/exists`/`/regex`, the numeric comparison matchers, the
`double_value/precision<n>` matcher, and collection `/include`/`/count`
(`/exclude`, `/all`, `/approx`) and opt-in fields (`IncludeValues()`,
`IncludeTimestamps()`, `IncludeExemplars()`, type-specific histogram fields) are
tracked as follow-ups under that issue.
