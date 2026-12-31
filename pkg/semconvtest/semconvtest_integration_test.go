// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build integration

package semconvtest_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/ptrace"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/semconvtest"
)

// recordingTB wraps a *testing.T and captures failures reported via Errorf,
// so tests can assert that semconvtest marks violations as test failures
// without failing the real test. Fatal infrastructure errors still pass
// through to the embedded testing.TB.
type recordingTB struct {
	testing.TB
	failed bool
	errors []string
}

func (r *recordingTB) Errorf(format string, args ...any) {
	r.failed = true
	r.errors = append(r.errors, fmt.Sprintf(format, args...))
}

// findingDetails holds the fields we care about from a finding's context
// payload. Weaver renamed the field from attribute_name to attribute_key in
// v0.24, so both are accepted.
type findingDetails struct {
	AttributeKey  string `json:"attribute_key,omitempty"`
	AttributeName string `json:"attribute_name,omitempty"`
}

func getAttributeName(f semconvtest.PolicyFinding) string {
	var details findingDetails
	if err := json.Unmarshal(f.Context, &details); err != nil {
		return ""
	}
	if details.AttributeKey != "" {
		return details.AttributeKey
	}
	return details.AttributeName
}

func findViolationByAttributeName(violations []semconvtest.PolicyFinding, attrName string) *semconvtest.PolicyFinding {
	for i, v := range violations {
		if v.ID == "missing_attribute" && getAttributeName(v) == attrName {
			return &violations[i]
		}
	}
	return nil
}

func findViolationByID(violations []semconvtest.PolicyFinding, id string) *semconvtest.PolicyFinding {
	for i, v := range violations {
		if v.ID == id {
			return &violations[i]
		}
	}
	return nil
}

func TestWeaverLogs(t *testing.T) {
	logs := plog.NewLogs()
	res := logs.ResourceLogs().AppendEmpty()
	res.Resource().Attributes().PutStr("invalid.resource.attribute", "value")
	scope := res.ScopeLogs().AppendEmpty()
	record := scope.LogRecords().AppendEmpty()
	record.Body().SetStr("hi I am a log")

	rec := &recordingTB{TB: t}
	violations := semconvtest.TestLogs(rec, logs)

	require.True(t, rec.failed, "expected TestLogs to mark the test as failed")
	require.Len(t, violations, 1, "expected 1 violation: resource attr")

	resourceAttrViolation := findViolationByAttributeName(violations, "invalid.resource.attribute")
	require.NotNil(t, resourceAttrViolation, "expected violation for invalid.resource.attribute")
	require.Equal(t, semconvtest.FindingLevelViolation, resourceAttrViolation.Level)
}

func TestWeaverMetrics(t *testing.T) {
	metrics := pmetric.NewMetrics()
	res := metrics.ResourceMetrics().AppendEmpty()
	res.Resource().Attributes().PutStr("invalid.resource.attribute", "value")
	scope := res.ScopeMetrics().AppendEmpty()
	metric := scope.Metrics().AppendEmpty()
	metric.SetName("invalid.metric.name")
	metric.SetUnit("1")
	gauge := metric.SetEmptyGauge()
	dp := gauge.DataPoints().AppendEmpty()
	dp.SetIntValue(42)
	dp.Attributes().PutStr("invalid.datapoint.attribute", "value")

	rec := &recordingTB{TB: t}
	violations := semconvtest.TestMetrics(rec, metrics)

	require.True(t, rec.failed, "expected TestMetrics to mark the test as failed")
	require.Len(t, violations, 3, "expected 3 violations: resource attr, metric, and data point attr")

	resourceAttrViolation := findViolationByAttributeName(violations, "invalid.resource.attribute")
	require.NotNil(t, resourceAttrViolation, "expected violation for invalid.resource.attribute")
	require.Equal(t, semconvtest.FindingLevelViolation, resourceAttrViolation.Level)

	metricViolation := findViolationByID(violations, "missing_metric")
	require.NotNil(t, metricViolation, "expected missing_metric violation")
	require.Equal(t, semconvtest.FindingLevelViolation, metricViolation.Level)

	dataPointAttrViolation := findViolationByAttributeName(violations, "invalid.datapoint.attribute")
	require.NotNil(t, dataPointAttrViolation, "expected violation for invalid.datapoint.attribute (tests data point traversal)")
	require.Equal(t, semconvtest.FindingLevelViolation, dataPointAttrViolation.Level)
}

func TestWeaverTraces(t *testing.T) {
	traces := ptrace.NewTraces()
	res := traces.ResourceSpans().AppendEmpty()
	res.Resource().Attributes().PutStr("invalid.resource.attribute", "value")
	scope := res.ScopeSpans().AppendEmpty()
	span := scope.Spans().AppendEmpty()
	span.SetName("test-span")
	span.SetKind(ptrace.SpanKindClient)
	span.Attributes().PutStr("invalid.span.attribute", "value")

	rec := &recordingTB{TB: t}
	violations := semconvtest.TestTraces(rec, traces)

	require.True(t, rec.failed, "expected TestTraces to mark the test as failed")
	require.Len(t, violations, 2, "expected 2 violations: resource attr and span attr")

	resourceAttrViolation := findViolationByAttributeName(violations, "invalid.resource.attribute")
	require.NotNil(t, resourceAttrViolation, "expected violation for invalid.resource.attribute")
	require.Equal(t, semconvtest.FindingLevelViolation, resourceAttrViolation.Level)

	spanAttrViolation := findViolationByAttributeName(violations, "invalid.span.attribute")
	require.NotNil(t, spanAttrViolation, "expected violation for invalid.span.attribute (tests span traversal)")
	require.Equal(t, semconvtest.FindingLevelViolation, spanAttrViolation.Level)
}

func TestValidateWeaverVersion(t *testing.T) {
	tests := []struct {
		name    string
		version string
		wantErr bool
	}{
		{name: "minimum supported version passes", version: "v0.22.1", wantErr: false},
		{name: "older version rejected", version: "v0.21.2", wantErr: true},
		{name: "missing v prefix is normalized", version: "0.23.0", wantErr: false},
		{name: "missing v prefix on old version rejected", version: "0.21.0", wantErr: true},
		{name: "non-semver tag passed through", version: "sha-abc123", wantErr: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := semconvtest.ValidateWeaverVersion(tt.version)
			if tt.wantErr {
				require.ErrorContains(t, err, "is not supported")
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestResolveRegistry(t *testing.T) {
	tests := []struct {
		name    string
		opts    []semconvtest.WeaverOption
		want    string
		wantErr string
	}{
		{
			name: "no options resolve to the pinned default registry",
			want: semconvtest.DefaultRegistry,
		},
		{
			name: "schema URL overrides the default registry",
			opts: []semconvtest.WeaverOption{semconvtest.WithSchemaURL("https://opentelemetry.io/schemas/1.34.0")},
			want: "https://github.com/open-telemetry/semantic-conventions.git@v1.34.0[model]",
		},
		{
			name:    "http scheme rejected",
			opts:    []semconvtest.WeaverOption{semconvtest.WithSchemaURL("http://opentelemetry.io/schemas/1.34.0")},
			wantErr: "use WithRegistry",
		},
		{
			name:    "non-opentelemetry.io host rejected",
			opts:    []semconvtest.WeaverOption{semconvtest.WithSchemaURL("https://example.com/schemas/1.34.0")},
			wantErr: "use WithRegistry",
		},
		{
			name:    "missing version rejected",
			opts:    []semconvtest.WeaverOption{semconvtest.WithSchemaURL("https://opentelemetry.io/schemas/")},
			wantErr: "valid semantic-conventions version",
		},
		{
			name:    "non-semver version rejected",
			opts:    []semconvtest.WeaverOption{semconvtest.WithSchemaURL("https://opentelemetry.io/schemas/latest")},
			wantErr: "valid semantic-conventions version",
		},
		{
			name:    "semver shorthand rejected",
			opts:    []semconvtest.WeaverOption{semconvtest.WithSchemaURL("https://opentelemetry.io/schemas/1.34")},
			wantErr: "valid semantic-conventions version",
		},
		{
			name:    "prerelease version rejected",
			opts:    []semconvtest.WeaverOption{semconvtest.WithSchemaURL("https://opentelemetry.io/schemas/1.34.0-rc.1")},
			wantErr: "valid semantic-conventions version",
		},
		{
			name:    "build metadata rejected",
			opts:    []semconvtest.WeaverOption{semconvtest.WithSchemaURL("https://opentelemetry.io/schemas/1.34.0+custom")},
			wantErr: "valid semantic-conventions version",
		},
		{
			name:    "trailing slash rejected",
			opts:    []semconvtest.WeaverOption{semconvtest.WithSchemaURL("https://opentelemetry.io/schemas/1.34.0/")},
			wantErr: "valid semantic-conventions version",
		},
		{
			name: "weaver v0.29.0 boundary applies the strict floor",
			opts: []semconvtest.WeaverOption{
				semconvtest.WithVersion("v0.29.0"),
				semconvtest.WithSchemaURL("https://opentelemetry.io/schemas/1.27.0"),
			},
			wantErr: "minimum v1.28.0",
		},
		{
			name: "empty weaver version uses the default's floor",
			opts: []semconvtest.WeaverOption{
				semconvtest.WithVersion(""),
				semconvtest.WithSchemaURL("https://opentelemetry.io/schemas/1.27.0"),
			},
			wantErr: "minimum v1.28.0",
		},
		{
			name:    "schema version below the default weaver's floor rejected",
			opts:    []semconvtest.WeaverOption{semconvtest.WithSchemaURL("https://opentelemetry.io/schemas/1.27.0")},
			wantErr: "minimum v1.28.0",
		},
		{
			name: "schema version at the default weaver's floor accepted",
			opts: []semconvtest.WeaverOption{semconvtest.WithSchemaURL("https://opentelemetry.io/schemas/1.28.0")},
			want: "https://github.com/open-telemetry/semantic-conventions.git@v1.28.0[model]",
		},
		{
			name: "weaver below v0.29.0 keeps the v1.26.0 floor",
			opts: []semconvtest.WeaverOption{
				semconvtest.WithVersion("v0.28.0"),
				semconvtest.WithSchemaURL("https://opentelemetry.io/schemas/1.26.0"),
			},
			want: "https://github.com/open-telemetry/semantic-conventions.git@v1.26.0[model]",
		},
		{
			name: "weaver version without v prefix is normalized for the floor",
			opts: []semconvtest.WeaverOption{
				semconvtest.WithVersion("0.29.0"),
				semconvtest.WithSchemaURL("https://opentelemetry.io/schemas/1.27.0"),
			},
			wantErr: "minimum v1.28.0",
		},
		{
			name: "latest weaver uses the newest floor",
			opts: []semconvtest.WeaverOption{
				semconvtest.WithVersion("latest"),
				semconvtest.WithSchemaURL("https://opentelemetry.io/schemas/1.26.0"),
			},
			wantErr: "minimum v1.28.0",
		},
		{
			name: "non-semver weaver tag keeps the conservative v1.26.0 floor",
			opts: []semconvtest.WeaverOption{
				semconvtest.WithVersion("sha-abc123"),
				semconvtest.WithSchemaURL("https://opentelemetry.io/schemas/1.26.0"),
			},
			want: "https://github.com/open-telemetry/semantic-conventions.git@v1.26.0[model]",
		},
		{
			name: "schema version below every floor rejected under an old weaver",
			opts: []semconvtest.WeaverOption{
				semconvtest.WithVersion("v0.28.0"),
				semconvtest.WithSchemaURL("https://opentelemetry.io/schemas/1.25.0"),
			},
			wantErr: "minimum v1.26.0",
		},
		{
			name:    "empty schema URL rejected",
			opts:    []semconvtest.WeaverOption{semconvtest.WithSchemaURL("")},
			wantErr: "use WithRegistry",
		},
		{
			name: "schema URL then registry rejected",
			opts: []semconvtest.WeaverOption{
				semconvtest.WithSchemaURL("https://opentelemetry.io/schemas/1.34.0"),
				semconvtest.WithRegistry("custom"),
			},
			wantErr: "cannot be combined",
		},
		{
			name: "registry then schema URL rejected",
			opts: []semconvtest.WeaverOption{
				semconvtest.WithRegistry("custom"),
				semconvtest.WithSchemaURL("https://opentelemetry.io/schemas/1.34.0"),
			},
			wantErr: "cannot be combined",
		},
		{
			name: "empty registry and schema URL rejected",
			opts: []semconvtest.WeaverOption{
				semconvtest.WithRegistry(""),
				semconvtest.WithSchemaURL("https://opentelemetry.io/schemas/1.34.0"),
			},
			wantErr: "cannot be combined",
		},
		{
			name: "empty registry restores weaver's default",
			opts: []semconvtest.WeaverOption{semconvtest.WithRegistry("")},
			want: "",
		},
		{
			name:    "unsupported weaver version rejected during resolution",
			opts:    []semconvtest.WeaverOption{semconvtest.WithVersion("v0.21.0")},
			wantErr: "is not supported",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := semconvtest.ResolvedRegistry(tt.opts...)
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.want, got)
		})
	}
}

func TestWeaverMetricsWithSchemaURL(t *testing.T) {
	metrics := pmetric.NewMetrics()
	res := metrics.ResourceMetrics().AppendEmpty()
	res.Resource().Attributes().PutStr("invalid.resource.attribute", "value")

	// The schema version is pinned to the default Weaver's registry floor.
	// It is not the default registry version, so the run must fetch a
	// registry that only WithSchemaURL selects, and it is the oldest release
	// the pinned Weaver claims to load, so a Weaver bump that raises the
	// real floor fails in its own update PR.
	schemaURL := "https://opentelemetry.io/schemas/" + strings.TrimPrefix(semconvtest.DefaultRegistryFloor, "v")
	floorRegistry, err := semconvtest.ResolvedRegistry(semconvtest.WithSchemaURL(schemaURL))
	require.NoError(t, err)
	require.NotEqual(t, semconvtest.DefaultRegistry, floorRegistry, "the floor test must not degenerate into testing the default registry")

	rec := &recordingTB{TB: t}
	violations := semconvtest.TestMetrics(rec, metrics, semconvtest.WithSchemaURL(schemaURL))

	require.True(t, rec.failed, "expected TestMetrics to mark the test as failed")
	resourceAttrViolation := findViolationByAttributeName(violations, "invalid.resource.attribute")
	require.NotNil(t, resourceAttrViolation, "expected violation for invalid.resource.attribute")
}

func TestDoRequestResponseBodyLimit(t *testing.T) {
	tests := []struct {
		name        string
		bodySize    int
		wantErr     bool
		wantBodyLen int
	}{
		{
			name:        "at limit",
			bodySize:    semconvtest.MaxWeaverResponseBodySizeForTest,
			wantBodyLen: semconvtest.MaxWeaverResponseBodySizeForTest,
		},
		{
			name:     "over limit",
			bodySize: semconvtest.MaxWeaverResponseBodySizeForTest + 1,
			wantErr:  true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if _, err := io.WriteString(w, strings.Repeat("x", tt.bodySize)); err != nil {
					t.Errorf("failed to write response body: %v", err)
				}
			}))
			defer server.Close()

			body, err := semconvtest.DoRequestForTest(t.Context(), http.MethodGet, server.URL)
			if tt.wantErr {
				require.ErrorContains(t, err, fmt.Sprintf("response body exceeds %d bytes", semconvtest.MaxWeaverResponseBodySizeForTest))
				require.Nil(t, body)
				return
			}

			require.NoError(t, err)
			require.Len(t, body, tt.wantBodyLen)
		})
	}
}
