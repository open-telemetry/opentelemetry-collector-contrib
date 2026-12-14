// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package e2e

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/ptrace"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/common/testutil"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/contexts/ottllog"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/contexts/ottlspan"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/contexts/ottlspanevent"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/internal/lambda"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/internal/metadata"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/internal/slicegetter"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/ottlfuncs"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/pdatatest/plogtest"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/pdatatest/ptracetest"
)

var (
	TestLogTime      = time.Date(2020, 2, 11, 20, 26, 12, 321, time.UTC)
	TestLogTimestamp = pcommon.NewTimestampFromTime(TestLogTime)

	TestObservedTime      = time.Date(2020, 2, 11, 20, 26, 13, 789, time.UTC)
	TestObservedTimestamp = pcommon.NewTimestampFromTime(TestObservedTime)

	traceID = [16]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}
	spanID  = [8]byte{1, 2, 3, 4, 5, 6, 7, 8}
)

func Test_e2e_editors(t *testing.T) {
	tests := []struct {
		statement string
		want      func(tCtx *ottllog.TransformContext)
	}{
		{
			statement: `clear(attributes)`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().Clear()
			},
		},
		{
			statement: `clear(attributes["http.method"])`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("http.method", "")
			},
		},
		{
			statement: `clear(body)`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Body().SetStr("")
			},
		},
		{
			statement: `clear(attributes["foo"])`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutEmptyMap("foo")
			},
		},
		{
			statement: `clear(attributes["slice2"])`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutEmptySlice("slice2")
			},
		},
		{
			statement: `clear(span_id)`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().SetSpanID(pcommon.NewSpanIDEmpty())
			},
		},
		{
			statement: `clear(trace_id)`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().SetTraceID(pcommon.NewTraceIDEmpty())
			},
		},
		{
			statement: `clear(time)`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().SetTimestamp(pcommon.NewTimestampFromTime(time.Time{}))
			},
		},
		{
			statement: `clear(severity_number)`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().SetSeverityNumber(0)
			},
		},
		{
			statement: `clear(dropped_attributes_count)`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().SetDroppedAttributesCount(0)
			},
		},
		{
			statement: `delete_key(attributes, "http.method")`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().Remove("http.method")
			},
		},
		{
			statement: `delete_matching_keys(attributes, "^http")`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().Remove("http.method")
				tCtx.GetLogRecord().Attributes().Remove("http.path")
				tCtx.GetLogRecord().Attributes().Remove("http.url")
			},
		},
		{
			statement: `keep_matching_keys(attributes, "^http")`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().Remove("flags")
				tCtx.GetLogRecord().Attributes().Remove("total.string")
				tCtx.GetLogRecord().Attributes().Remove("foo")
				tCtx.GetLogRecord().Attributes().Remove("things")
				tCtx.GetLogRecord().Attributes().Remove("conflict.conflict1")
				tCtx.GetLogRecord().Attributes().Remove("conflict")
				tCtx.GetLogRecord().Attributes().Remove("slice2")
			},
		},
		{
			statement: `keep_matching_keys(attributes, Concat(["^", "http"], ""))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().Remove("flags")
				tCtx.GetLogRecord().Attributes().Remove("total.string")
				tCtx.GetLogRecord().Attributes().Remove("foo")
				tCtx.GetLogRecord().Attributes().Remove("things")
				tCtx.GetLogRecord().Attributes().Remove("conflict.conflict1")
				tCtx.GetLogRecord().Attributes().Remove("conflict")
				tCtx.GetLogRecord().Attributes().Remove("slice2")
			},
		},
		{
			statement: `flatten(attributes)`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().Remove("foo")
				tCtx.GetLogRecord().Attributes().Remove("conflict.conflict1")
				tCtx.GetLogRecord().Attributes().Remove("conflict")
				tCtx.GetLogRecord().Attributes().PutStr("foo.bar", "pass")
				tCtx.GetLogRecord().Attributes().PutStr("foo.flags", "pass")
				tCtx.GetLogRecord().Attributes().PutStr("foo.slice.0", "val")
				tCtx.GetLogRecord().Attributes().PutStr("foo.nested.test", "pass")
				tCtx.GetLogRecord().Attributes().PutStr("conflict.conflict1.conflict2", "nopass")

				tCtx.GetLogRecord().Attributes().Remove("things")
				tCtx.GetLogRecord().Attributes().PutStr("things.0.name", "foo")
				tCtx.GetLogRecord().Attributes().PutInt("things.0.value", 2)
				tCtx.GetLogRecord().Attributes().PutStr("things.1.name", "bar")
				tCtx.GetLogRecord().Attributes().PutInt("things.1.value", 5)

				tCtx.GetLogRecord().Attributes().Remove("slice2")
				tCtx.GetLogRecord().Attributes().PutStr("slice2.0", "val")
				tCtx.GetLogRecord().Attributes().PutStr("slice2.1", "foo")
				tCtx.GetLogRecord().Attributes().PutStr("slice2.2", "bar")
				tCtx.GetLogRecord().Attributes().PutStr("slice2.3", "baz")
			},
		},
		{
			statement: `flatten(attributes, "test")`,
			want: func(tCtx *ottllog.TransformContext) {
				m := pcommon.NewMap()
				m.PutStr("test.http.method", "get")
				m.PutStr("test.http.path", "/health")
				m.PutStr("test.http.url", "http://localhost/health")
				m.PutStr("test.flags", "A|B|C")
				m.PutStr("test.total.string", "123456789")

				m.PutStr("test.foo.bar", "pass")
				m.PutStr("test.foo.flags", "pass")
				m.PutStr("test.foo.bar", "pass")
				m.PutStr("test.foo.flags", "pass")
				m.PutStr("test.foo.slice.0", "val")
				m.PutStr("test.foo.nested.test", "pass")
				m.PutStr("test.conflict.conflict1.conflict2", "nopass")

				m.PutStr("test.things.0.name", "foo")
				m.PutInt("test.things.0.value", 2)
				m.PutStr("test.things.1.name", "bar")
				m.PutInt("test.things.1.value", 5)

				m.PutStr("test.slice2.0", "val")
				m.PutStr("test.slice2.1", "foo")
				m.PutStr("test.slice2.2", "bar")
				m.PutStr("test.slice2.3", "baz")
				m.CopyTo(tCtx.GetLogRecord().Attributes())
			},
		},
		{
			statement: `flatten(attributes, "test", resolveConflicts=true)`,
			want: func(tCtx *ottllog.TransformContext) {
				m := pcommon.NewMap()
				m.PutStr("test.http.method", "get")
				m.PutStr("test.http.path", "/health")
				m.PutStr("test.http.url", "http://localhost/health")
				m.PutStr("test.flags", "A|B|C")
				m.PutStr("test.total.string", "123456789")
				m.PutStr("test.foo.bar", "pass")
				m.PutStr("test.foo.flags", "pass")
				m.PutStr("test.foo.bar", "pass")
				m.PutStr("test.foo.flags", "pass")
				m.PutStr("test.foo.slice", "val")
				m.PutStr("test.foo.nested.test", "pass")

				m.PutStr("test.conflict.conflict1.conflict2", "pass")
				m.PutStr("test.conflict.conflict1.conflict2.0", "nopass")

				m.PutStr("test.things.0.name", "foo")
				m.PutInt("test.things.0.value", 2)

				m.PutStr("test.things.1.name", "bar")
				m.PutInt("test.things.1.value", 5)

				m.PutStr("test.slice2", "val")
				m.PutStr("test.slice2.0", "foo")
				m.PutStr("test.slice2.1", "bar")
				m.PutStr("test.slice2.2", "baz")

				m.CopyTo(tCtx.GetLogRecord().Attributes())
			},
		},
		{
			statement: `flatten(attributes, depth=1)`,
			want: func(tCtx *ottllog.TransformContext) {
				m := pcommon.NewMap()
				m.PutStr("http.method", "get")
				m.PutStr("http.path", "/health")
				m.PutStr("http.url", "http://localhost/health")
				m.PutStr("flags", "A|B|C")
				m.PutStr("total.string", "123456789")
				m.PutStr("foo.bar", "pass")
				m.PutStr("foo.flags", "pass")
				m.PutStr("foo.bar", "pass")
				m.PutStr("foo.flags", "pass")
				m.PutStr("slice2.0", "val")
				m.PutStr("slice2.1", "foo")
				m.PutStr("slice2.2", "bar")
				m.PutStr("slice2.3", "baz")
				m.PutEmptySlice("foo.slice").AppendEmpty().SetStr("val")
				m.PutStr("conflict.conflict1.conflict2", "nopass")
				mm := m.PutEmptyMap("conflict.conflict1")
				mm.PutStr("conflict2", "pass")

				m1 := m.PutEmptyMap("things.0")
				m1.PutStr("name", "foo")
				m1.PutInt("value", 2)

				m2 := m.PutEmptyMap("things.1")
				m2.PutStr("name", "bar")
				m2.PutInt("value", 5)

				m3 := m.PutEmptyMap("foo.nested")
				m3.PutStr("test", "pass")
				m.CopyTo(tCtx.GetLogRecord().Attributes())
			},
		},
		{
			statement: `keep_keys(attributes, ["flags", "total.string"])`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().Remove("http.method")
				tCtx.GetLogRecord().Attributes().Remove("http.path")
				tCtx.GetLogRecord().Attributes().Remove("http.url")
				tCtx.GetLogRecord().Attributes().Remove("foo")
				tCtx.GetLogRecord().Attributes().Remove("things")
				tCtx.GetLogRecord().Attributes().Remove("conflict.conflict1")
				tCtx.GetLogRecord().Attributes().Remove("conflict")
				tCtx.GetLogRecord().Attributes().Remove("slice2")
			},
		},
		{
			statement: `limit(attributes, 100, [])`,
			want:      func(*ottllog.TransformContext) {},
		},
		{
			statement: `limit(attributes, 1, ["total.string"])`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().Remove("http.method")
				tCtx.GetLogRecord().Attributes().Remove("http.path")
				tCtx.GetLogRecord().Attributes().Remove("http.url")
				tCtx.GetLogRecord().Attributes().Remove("flags")
				tCtx.GetLogRecord().Attributes().Remove("foo")
				tCtx.GetLogRecord().Attributes().Remove("things")
				tCtx.GetLogRecord().Attributes().Remove("conflict.conflict1")
				tCtx.GetLogRecord().Attributes().Remove("conflict")
				tCtx.GetLogRecord().Attributes().Remove("slice2")
			},
		},
		{
			statement: `merge_maps(attributes, attributes["foo"], "insert")`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("bar", "pass")
				s := tCtx.GetLogRecord().Attributes().PutEmptySlice("slice")
				v := s.AppendEmpty()
				v.SetStr("val")
				m2 := tCtx.GetLogRecord().Attributes().PutEmptyMap("nested")
				m2.PutStr("test", "pass")
			},
		},
		{
			statement: `merge_maps(attributes, attributes["foo"], "update")`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("flags", "pass")
			},
		},
		{
			statement: `merge_maps(attributes, attributes["foo"], "upsert")`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("bar", "pass")
				tCtx.GetLogRecord().Attributes().PutStr("flags", "pass")
				s := tCtx.GetLogRecord().Attributes().PutEmptySlice("slice")
				v := s.AppendEmpty()
				v.SetStr("val")
				m2 := tCtx.GetLogRecord().Attributes().PutEmptyMap("nested")
				m2.PutStr("test", "pass")
			},
		},
		{
			statement: `merge_maps(attributes, {"map_literal": {"list": [{"foo":"bar"}, "test"]}}, "upsert")`,
			want: func(tCtx *ottllog.TransformContext) {
				mapAttr := tCtx.GetLogRecord().Attributes().PutEmptyMap("map_literal")
				l := mapAttr.PutEmptySlice("list")
				l.AppendEmpty().SetEmptyMap().PutStr("foo", "bar")
				l.AppendEmpty().SetStr("test")
			},
		},
		{
			statement: `replace_all_matches(attributes, "*/*", "test")`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("http.path", "test")
				tCtx.GetLogRecord().Attributes().PutStr("http.url", "test")
			},
		},
		{
			statement: `replace_all_matches(attributes, Concat(["*","/","*"],""), "test")`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("http.path", "test")
				tCtx.GetLogRecord().Attributes().PutStr("http.url", "test")
			},
		},
		{
			statement: `replace_all_patterns(attributes, "key", "^http", "test")`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().Remove("http.method")
				tCtx.GetLogRecord().Attributes().Remove("http.path")
				tCtx.GetLogRecord().Attributes().Remove("http.url")
				tCtx.GetLogRecord().Attributes().PutStr("test.method", "get")
				tCtx.GetLogRecord().Attributes().PutStr("test.path", "/health")
				tCtx.GetLogRecord().Attributes().PutStr("test.url", "http://localhost/health")
			},
		},
		{
			statement: `replace_all_patterns(attributes, "value", "/", "@")`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("http.path", "@health")
				tCtx.GetLogRecord().Attributes().PutStr("http.url", "http:@@localhost@health")
			},
		},
		{
			statement: `replace_match(attributes["http.path"], Concat(["*","/","*"],""), "test")`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("http.path", "test")
			},
		},
		{
			statement: `replace_all_patterns(attributes, "value", Concat(["/","health"],""), "@")`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("http.path", "@")
				tCtx.GetLogRecord().Attributes().PutStr("http.url", "http://localhost@")
			},
		},
		{
			statement: `replace_match(attributes["http.path"], "*/*", "test")`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("http.path", "test")
			},
		},
		{
			statement: `replace_pattern(attributes["http.path"], "/", "@")`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("http.path", "@health")
			},
		},
		{
			statement: `replace_pattern(attributes["http.path"], Concat(["/","health"],""), "@")`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("http.path", "@")
			},
		},
		{
			statement: `replace_pattern(attributes["http.path"], "/", "@", SHA256)`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("http.path", "c3641f8544d7c02f3580b07c0f9887f0c6a27ff5ab1d4a3e29caf197cfc299aehealth")
			},
		},
		{
			statement: `set(attributes["test"], "pass")`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "pass")
			},
		},
		{
			statement: `set(attributes["test"], nil)`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutEmpty("test")
			},
		},
		{
			statement: `set(attributes["test"], "nil")`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "nil")
			},
		},
		{
			statement: `set(attributes["test"], attributes["unknown"])`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutEmpty("test")
			},
		},
		{
			statement: `set(attributes["foo"]["test"], "pass")`,
			want: func(tCtx *ottllog.TransformContext) {
				v, _ := tCtx.GetLogRecord().Attributes().Get("foo")
				v.Map().PutStr("test", "pass")
			},
		},
		{
			statement: `truncate_all(attributes, 100)`,
			want:      func(*ottllog.TransformContext) {},
		},
		{
			statement: `truncate_all(attributes, 1)`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("http.method", "g")
				tCtx.GetLogRecord().Attributes().PutStr("http.path", "/")
				tCtx.GetLogRecord().Attributes().PutStr("http.url", "h")
				tCtx.GetLogRecord().Attributes().PutStr("flags", "A")
				tCtx.GetLogRecord().Attributes().PutStr("total.string", "1")
			},
		},
		{
			statement: `stringify_all(attributes)`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("conflict", `{"conflict1":{"conflict2":"pass"}}`)
				tCtx.GetLogRecord().Attributes().PutStr("conflict.conflict1", `{"conflict2":"nopass"}`)
				tCtx.GetLogRecord().Attributes().PutStr("foo", `{"bar":"pass","flags":"pass","nested":{"test":"pass"},"slice":["val"]}`)
				tCtx.GetLogRecord().Attributes().PutStr("slice2", `["val","foo","bar","baz"]`)
				tCtx.GetLogRecord().Attributes().PutStr("things", `[{"name":"foo","value":2},{"name":"bar","value":5}]`)
			},
		},
		{
			statement: `append(attributes["foo"]["slice"], "sample_value")`,
			want: func(tCtx *ottllog.TransformContext) {
				v, _ := tCtx.GetLogRecord().Attributes().Get("foo")
				sv, _ := v.Map().Get("slice")
				s := sv.Slice()
				s.AppendEmpty().SetStr("sample_value")
			},
		},
		{
			statement: `append(attributes["foo"]["flags"], "sample_value")`,
			want: func(tCtx *ottllog.TransformContext) {
				v, _ := tCtx.GetLogRecord().Attributes().Get("foo")
				s := v.Map().PutEmptySlice("flags")
				s.AppendEmpty().SetStr("pass")
				s.AppendEmpty().SetStr("sample_value")
			},
		},
		{
			statement: `append(attributes["foo"]["slice"], values=[5,6])`,
			want: func(tCtx *ottllog.TransformContext) {
				v, _ := tCtx.GetLogRecord().Attributes().Get("foo")
				sv, _ := v.Map().Get("slice")
				s := sv.Slice()
				s.AppendEmpty().SetInt(5)
				s.AppendEmpty().SetInt(6)
			},
		},
		{
			statement: `append(attributes["foo"]["new_slice"], values=[5,6])`,
			want: func(tCtx *ottllog.TransformContext) {
				v, _ := tCtx.GetLogRecord().Attributes().Get("foo")
				s := v.Map().PutEmptySlice("new_slice")
				s.AppendEmpty().SetInt(5)
				s.AppendEmpty().SetInt(6)
			},
		},
		{
			statement: `delete_index(attributes["slice2"], 0)`,
			want: func(tCtx *ottllog.TransformContext) {
				v, _ := tCtx.GetLogRecord().Attributes().Get("slice2")
				s := v.Slice()
				s.RemoveIf(func(v pcommon.Value) bool {
					return v.Str() == "val"
				})
			},
		},
		{
			statement: `delete_index(attributes["slice2"], Len(attributes["slice2"]) - 1)`,
			want: func(tCtx *ottllog.TransformContext) {
				v, _ := tCtx.GetLogRecord().Attributes().Get("slice2")
				s := v.Slice()
				s.RemoveIf(func(v pcommon.Value) bool {
					return v.Str() == "baz"
				})
			},
		},
		{
			statement: `delete_index(attributes["slice2"], 1, endIndex=3)`,
			want: func(tCtx *ottllog.TransformContext) {
				v, _ := tCtx.GetLogRecord().Attributes().Get("slice2")
				s := v.Slice()
				s.RemoveIf(func(v pcommon.Value) bool {
					return (v.Str() == "foo" || v.Str() == "bar")
				})
			},
		},
		{
			statement: `delete_index(attributes["slice2"], Index(attributes["slice2"], "foo"))`,
			want: func(tCtx *ottllog.TransformContext) {
				v, _ := tCtx.GetLogRecord().Attributes().Get("slice2")
				s := v.Slice()
				s.RemoveIf(func(v pcommon.Value) bool {
					return v.Str() == "foo"
				})
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.statement, func(t *testing.T) {
			logStatements, err := parseStatementWithAndWithoutPathContext(tt.statement)
			require.NoError(t, err)

			for _, statement := range logStatements {
				tCtx := constructLogTransformContextEditors()
				_, _, err = statement.Execute(t.Context(), tCtx)
				require.NoError(t, err)

				exTCtx := constructLogTransformContextEditors()
				tt.want(exTCtx)

				require.NoError(t, plogtest.CompareResourceLogs(newResourceLogs(exTCtx), newResourceLogs(tCtx)))
				tCtx.Close()
				exTCtx.Close()
			}
		})
	}
}

func Test_e2e_converters(t *testing.T) {
	t.Cleanup(testutil.SetFeatureGateForTest(t, metadata.PkgOttlEnableDynamicMapKeysFeatureGate, true))
	tests := []struct {
		statement string
		want      func(tCtx *ottllog.TransformContext)
		wantErr   bool
		errMsg    string
	}{
		{
			statement: `set(attributes["newOne"], attributes[1])`,
			want:      func(*ottllog.TransformContext) {},
			errMsg:    "unable to resolve a string index in map: invalid key type",
		},
		{
			statement: `set(attributes["array"][0.0], "bar")`,
			want:      func(*ottllog.TransformContext) {},
			errMsg:    "unable to resolve an integer index in slice: could not resolve key for map/slice, expecting 'int64' but got 'float64'",
		},
		{
			statement: `set(attributes["array"][ConvertCase(attributes["A|B|C"], "upper")], "bar")`,
			want:      func(*ottllog.TransformContext) {},
			errMsg:    "unable to resolve an integer index in slice: could not resolve key for map/slice, expecting 'int64'",
		},
		{
			statement: `set(attributes[ConvertCase(attributes["A|B|C"], "upper")], "myvalue")`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("SOMETHING", "myvalue")
			},
		},
		{
			statement: `set(attributes[ConvertCase(attributes[attributes["flags"]], "upper")], "myvalue")`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("SOMETHING", "myvalue")
			},
		},
		{
			statement: `set(attributes[attributes["flags"]], "something33")`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("A|B|C", "something33")
			},
		},
		{
			statement: `set(attributes[attributes[attributes["flags"]]], "something2")`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("something", "something2")
			},
		},
		{
			statement: `set(body, attributes["things"][Len(attributes["things"]) - 1]["name"])`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Body().SetStr("bar")
			},
		},
		{
			statement: `set(body, attributes["things"][attributes["int_value"] + 1]["name"])`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Body().SetStr("bar")
			},
		},
		{
			statement: `set(body, attributes[attributes["foo"][attributes["slice"]][attributes["int_value"] + 1 - 1]])`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Body().SetStr("val2")
			},
		},
		{
			statement: `set(body, attributes[attributes["foo"][attributes["slice"]][attributes["int_value"]]])`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Body().SetStr("val2")
			},
		},
		{
			statement: `set(resource.attributes[attributes["flags"]], "something33")`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetResource().Attributes().PutStr("A|B|C", "something33")
			},
		},
		{
			statement: `set(resource.attributes[resource.attributes[attributes["flags"]]], "something33")`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetResource().Attributes().PutStr("newValue", "something33")
			},
		},
		{
			statement: `set(attributes[resource.attributes[attributes["flags"]]], "something33")`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("newValue", "something33")
			},
		},
		{
			statement: `set(body, attributes["array"])`,
			want: func(tCtx *ottllog.TransformContext) {
				arr := tCtx.GetLogRecord().Body().SetEmptySlice()
				arr0 := arr.AppendEmpty()
				arr0.SetStr("looong")
			},
		},
		{
			statement: `set(attributes["array"][attributes["int_value"]], 3)`,
			want: func(tCtx *ottllog.TransformContext) {
				arr := tCtx.GetLogRecord().Attributes().PutEmptySlice("array")
				arr0 := arr.AppendEmpty()
				arr0.SetInt(3)
			},
		},
		{
			statement: `set(attributes["test"], Base64Encode("pass"))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "cGFzcw==")
			},
		},
		{
			statement: `set(attributes["test"], Base64Encode("data+values/items", "base64-url"))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "ZGF0YSt2YWx1ZXMvaXRlbXM=")
			},
		},
		{
			statement: `set(attributes["test"], Decode("cGFzcw==", "base64"))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "pass")
			},
		},
		{
			statement: `set(attributes["test"], Decode("cGFzcw==", "base64"))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "pass")
			},
		},
		{
			statement: `set(attributes["decoded_base64"], Decode("cGFzcw==", attributes["encoding"]))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("decoded_base64", "pass")
			},
		},
		{
			statement: `set(attributes["test"], Coalesce([attributes["http.method"], attributes["http.path"], "fallback"]))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "get")
			},
		},
		{
			statement: `set(attributes["test"], Coalesce([attributes["nonexistent"], attributes["http.method"], "fallback"]))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "get")
			},
		},
		{
			statement: `set(attributes["test"], Coalesce([attributes["nonexistent"], attributes["also.missing"], "fallback"]))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "fallback")
			},
		},
		{
			statement: `set(attributes["test"], Concat(["A","B"], ":"))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "A:B")
			},
		},
		{
			statement: `set(attributes["test"], Concat(Split(attributes["flags"], "|"), ":"))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "A:B:C")
			},
		},
		{
			statement: `set(attributes["test"], Concat(attributes["primitiveValuesSlice"], ":"))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "value1:42:true")
			},
		},
		{
			statement: `set(attributes["test"], Concat(["A","B"], attributes["val"]))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "Aval2B")
			},
		},
		{
			statement: `set(attributes["test"], ConvertCase(attributes["http.method"], "upper"))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", http.MethodGet)
			},
		},
		{
			statement: `set(attributes["test"], ConvertCase("PASS", "lower"))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "pass")
			},
		},
		{
			statement: `set(attributes["test"], ConvertCase("fooBar", "snake"))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "foo_bar")
			},
		},
		{
			statement: `set(attributes["test"], ConvertCase("foo_bar", "camel"))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "FooBar")
			},
		},
		{
			statement: `set(attributes["test"], ToCamelCase("foo_bar"))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "FooBar")
			},
		},
		{
			statement: `set(attributes["test"], ToSnakeCase("fooBar"))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "foo_bar")
			},
		},
		{
			statement: `set(attributes["test"], ToUpperCase(attributes["http.method"]))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", http.MethodGet)
			},
		},
		{
			statement: `set(attributes["test"], ToLowerCase("PASS"))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "pass")
			},
		},
		{
			statement: `set(attributes["test"], ConvertAttributesToElementsXML("<Log id=\"1\"><Message>This is a log message!</Message></Log>"))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", `<Log><Message>This is a log message!</Message><id>1</id></Log>`)
			},
		},
		{
			statement: `set(body, ConvertTextToElementsXML("<a><b/>foo</a>"))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Body().SetStr("<a><b></b><value>foo</value></a>")
			},
		},
		{
			statement: `set(body, ConvertTextToElementsXML("<a><b/>foo</a><c><b/>bar</c>", "/a", "custom"))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Body().SetStr("<a><b></b><custom>foo</custom></a><c><b></b>bar</c>")
			},
		},
		{
			statement: `set(attributes["test"], ParseInt("0xAF", 0))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutInt("test", 175)
			},
		},
		{
			statement: `set(attributes["test"], ParseInt("12345", 10))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutInt("test", 12345)
			},
		},
		{
			statement: `set(attributes["test"], ParseInt("AF", 16))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutInt("test", 175)
			},
		},
		{
			statement: `set(attributes["test"], Double(1.0))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutDouble("test", 1.0)
			},
		},
		{
			statement: `set(attributes["test"], Double("1"))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutDouble("test", 1.0)
			},
		},
		{
			statement: `set(attributes["test"], Double(true))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutDouble("test", 1.0)
			},
		},
		{
			statement: `set(attributes["test"], Double(1))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutDouble("test", 1.0)
			},
		},
		{
			statement: `set(attributes["test"], "pass") where Time("10", "%M") - Time("01", "%M") < Duration("10m")`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "pass")
			},
		},
		{
			statement: `set(attributes["test"], ExtractPatterns("aa123bb", "(?P<numbers>\\d+)"))`,
			want: func(tCtx *ottllog.TransformContext) {
				m := tCtx.GetLogRecord().Attributes().PutEmptyMap("test")
				m.PutStr("numbers", "123")
			},
		},
		{
			statement: `set(attributes["test"], ExtractPatterns("aa123bb", Concat(["(?P", "<numbers>", "\\d+)"], "")))`,
			want: func(tCtx *ottllog.TransformContext) {
				m := tCtx.GetLogRecord().Attributes().PutEmptyMap("test")
				m.PutStr("numbers", "123")
			},
		},
		{
			statement: `set(attributes["test"], ExtractGrokPatterns("http://user:password@example.com:80/path?query=string", "%{ELB_URI}", true))`,
			want: func(tCtx *ottllog.TransformContext) {
				m := tCtx.GetLogRecord().Attributes().PutEmptyMap("test")
				m.PutStr("url.scheme", "http")
				m.PutStr("url.username", "user")
				m.PutStr("url.domain", "example.com")
				m.PutInt("url.port", 80)
				m.PutStr("url.path", "/path")
				m.PutStr("url.query", "query=string")
			},
		},
		{
			statement: `set(attributes["test"], ExtractGrokPatterns("http://user:password@example.com:80/path?query=string", Concat(["%{", "ELB_URI", "}"], ""), true))`,
			want: func(tCtx *ottllog.TransformContext) {
				m := tCtx.GetLogRecord().Attributes().PutEmptyMap("test")
				m.PutStr("url.scheme", "http")
				m.PutStr("url.username", "user")
				m.PutStr("url.domain", "example.com")
				m.PutInt("url.port", 80)
				m.PutStr("url.path", "/path")
				m.PutStr("url.query", "query=string")
			},
		},
		{
			statement: `set(attributes["test"], FNV("pass"))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutInt("test", 266877920130663416)
			},
		},
		{
			statement: `set(attributes["test"], Format("%03d-%s", [7, "test"]))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "007-test")
			},
		},
		{
			statement: `set(attributes["test"], Hour(Time("12", "%H")))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutInt("test", 12)
			},
		},
		{
			statement: `set(attributes["test"], Hours(Duration("90m")))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutDouble("test", 1.5)
			},
		},
		{
			statement: `set(attributes["test"], InsertXML("<a></a>", "/a", "<b></b>"))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "<a><b></b></a>")
			},
		},
		{
			statement: `set(attributes["test"], Int(1.0))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutInt("test", 1)
			},
		},
		{
			statement: `set(attributes["test"], Int("1"))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutInt("test", 1)
			},
		},
		{
			statement: `set(attributes["test"], Int(true))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutInt("test", 1)
			},
		},
		{
			statement: `set(attributes["test"], Int(1))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutInt("test", 1)
			},
		},
		{
			statement: `set(attributes["test"], GetXML("<a><b>1</b><c><b>2</b></c></a>", "/a//b"))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "<b>1</b><b>2</b>")
			},
		},
		{
			statement: `set(attributes["test"], Hex(1.0))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "3ff0000000000000")
			},
		},
		{
			statement: `set(attributes["test"], Hex(true))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "01")
			},
		},
		{
			statement: `set(attributes["test"], Hex(12))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "000000000000000c")
			},
		},
		{
			statement: `set(attributes["test"], Hex("12"))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "3132")
			},
		},
		{
			statement: `set(attributes["test"], "pass") where IsBool(false)`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "pass")
			},
		},
		{
			statement: `set(attributes["test"], "pass") where IsDouble(1.0)`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "pass")
			},
		},
		{
			statement: `set(attributes["test"], "pass") where IsMap(attributes["foo"])`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "pass")
			},
		},
		{
			statement: `set(attributes["test"], "pass") where IsList(attributes["foo"]["slice"])`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "pass")
			},
		},
		{
			statement: `set(attributes["test"], "pass") where IsMatch("aa123bb", "\\d{3}")`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "pass")
			},
		},
		{
			statement: `set(attributes["test"], "pass") where IsString("")`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "pass")
			},
		},
		{
			statement: `set(attributes["test"], "pass") where IsEmpty("")`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "pass")
			},
		},
		{
			statement: `set(attributes["test"], "pass") where not IsEmpty(attributes["foo"])`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "pass")
			},
		},
		{
			statement: `set(attributes["test"], IsEmpty(attributes["things"]))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutBool("test", false)
			},
		},
		{
			statement: `set(attributes["test"], IsEmpty(["a", "b"]))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutBool("test", false)
			},
		},
		{
			statement: `set(attributes["test"], Len(attributes["foo"]))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutInt("test", 4)
			},
		},
		{
			statement: `set(attributes["test"], Log(1))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutDouble("test", 0)
			},
		},
		{
			statement: `set(attributes["test"], IsValidLuhn("17893729974"))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutBool("test", true)
			},
		},
		{
			statement: `set(attributes["test"], IsValidLuhn(17893729975))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutBool("test", false)
			},
		},
		{
			statement: `set(attributes["test"], MD5("pass"))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "1a1dc91c907325c69271ddf0c944bc72")
			},
		},
		{
			statement: `set(attributes["test"], Microseconds(Duration("1ms")))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutInt("test", 1000)
			},
		},
		{
			statement: `set(attributes["test"], Milliseconds(Duration("1s")))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutInt("test", 1000)
			},
		},
		{
			statement: `set(attributes["test"], Minutes(Duration("1h")))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutDouble("test", 60)
			},
		},
		{
			statement: `set(attributes["test"], Murmur3Hash128("Hello World"))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "dbc2a0c1ab26631a27b4c09fcf1fe683")
			},
		},
		{
			statement: `set(attributes["test"], Murmur3Hash("Hello World"))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "ce837619")
			},
		},
		{
			statement: `set(attributes["test"], Nanoseconds(Duration("1ms")))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutInt("test", 1000000)
			},
		},
		{
			statement: `set(attributes["test"], "pass") where Now() - Now() < Duration("1h")`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "pass")
			},
		},
		{
			statement: `set(attributes["test"], ParseCSV("val1;val2;val3","header1|header2|header3",";","|","strict"))`,
			want: func(tCtx *ottllog.TransformContext) {
				m := tCtx.GetLogRecord().Attributes().PutEmptyMap("test")
				m.PutStr("header1", "val1")
				m.PutStr("header2", "val2")
				m.PutStr("header3", "val3")
			},
		},
		{
			statement: `set(attributes["test"], ParseCSV("val1,val2,val3","header1|header2|header3",headerDelimiter="|",mode="strict"))`,
			want: func(tCtx *ottllog.TransformContext) {
				m := tCtx.GetLogRecord().Attributes().PutEmptyMap("test")
				m.PutStr("header1", "val1")
				m.PutStr("header2", "val2")
				m.PutStr("header3", "val3")
			},
		},
		{
			statement: `set(attributes["test"], ParseJSON("{\"id\":1}"))`,
			want: func(tCtx *ottllog.TransformContext) {
				m := tCtx.GetLogRecord().Attributes().PutEmptyMap("test")
				m.PutDouble("id", 1)
			},
		},
		{
			statement: `set(attributes["test"], ParseJSON("[\"value1\",\"value2\"]"))`,
			want: func(tCtx *ottllog.TransformContext) {
				m := tCtx.GetLogRecord().Attributes().PutEmptySlice("test")
				m.AppendEmpty().SetStr("value1")
				m.AppendEmpty().SetStr("value2")
			},
		},
		{
			statement: `set(attributes["test"], ParseJSON("{ \"timestamp\": 1790259447635 }", true))`,
			want: func(tCtx *ottllog.TransformContext) {
				m := tCtx.GetLogRecord().Attributes().PutEmptyMap("test")
				m.PutInt("timestamp", 1790259447635)
			},
		},
		{
			statement: `set(attributes["test"], ParseJSON("{ \"timestamp\": 1790259447635 }", parse_ints=true))`,
			want: func(tCtx *ottllog.TransformContext) {
				m := tCtx.GetLogRecord().Attributes().PutEmptyMap("test")
				m.PutInt("timestamp", 1790259447635)
			},
		},
		{
			statement: `set(attributes["test"], ParseKeyValue("k1=v1 k2=v2"))`,
			want: func(tCtx *ottllog.TransformContext) {
				m := tCtx.GetLogRecord().Attributes().PutEmptyMap("test")
				m.PutStr("k1", "v1")
				m.PutStr("k2", "v2")
			},
		},
		{
			statement: `set(attributes["test"], ParseKeyValue("k1!v1_k2!v2", "!", "_"))`,
			want: func(tCtx *ottllog.TransformContext) {
				m := tCtx.GetLogRecord().Attributes().PutEmptyMap("test")
				m.PutStr("k1", "v1")
				m.PutStr("k2", "v2")
			},
		},
		{
			statement: `set(attributes["test"], ParseKeyValue("k1!v1_k2!\"v2__!__v2\"", "!", "_"))`,
			want: func(tCtx *ottllog.TransformContext) {
				m := tCtx.GetLogRecord().Attributes().PutEmptyMap("test")
				m.PutStr("k1", "v1")
				m.PutStr("k2", "v2__!__v2")
			},
		},
		{
			statement: `set(attributes["test"], ToKeyValueString(ParseKeyValue("k1=v1 k2=v2"), "=", " ", true))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "k1=v1 k2=v2")
			},
		},
		{
			statement: `set(attributes["test"], ToKeyValueString(ParseKeyValue("k1:v1,k2:v2", ":" , ","), ":", ",", true))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "k1:v1,k2:v2")
			},
		},
		{
			statement: `set(attributes["test"], ToKeyValueString(ParseKeyValue("k1=v1 k2=v2"), "!", "+", true))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "k1!v1+k2!v2")
			},
		},
		{
			statement: `set(attributes["test"], ToKeyValueString(ParseKeyValue("k1=v1 k2=v2=v3"), "=", " ", true))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "k1=v1 k2=\"v2=v3\"")
			},
		},
		{
			statement: `set(attributes["test"], Sort(Values({"key1": true, "key2": "value", "key3": 1})))`,
			want: func(tCtx *ottllog.TransformContext) {
				s := tCtx.GetLogRecord().Attributes().PutEmptySlice("test")

				s.AppendEmpty().SetInt(1)
				s.AppendEmpty().SetBool(true)
				s.AppendEmpty().SetStr("value")
			},
		},
		{
			statement: `set(attributes["test"], ParseSimplifiedXML("<Log><id>1</id><Message>This is a log message!</Message></Log>"))`,
			want: func(tCtx *ottllog.TransformContext) {
				attr := tCtx.GetLogRecord().Attributes().PutEmptyMap("test")
				log := attr.PutEmptyMap("Log")
				log.PutStr("id", "1")
				log.PutStr("Message", "This is a log message!")
			},
		},
		{
			statement: `set(attributes["test"], ParseXML("<Log id=\"1\"><Message>This is a log message!</Message></Log>"))`,
			want: func(tCtx *ottllog.TransformContext) {
				log := tCtx.GetLogRecord().Attributes().PutEmptyMap("test")
				log.PutStr("tag", "Log")

				attrs := log.PutEmptyMap("attributes")
				attrs.PutStr("id", "1")

				logChildren := log.PutEmptySlice("children")

				message := logChildren.AppendEmpty().SetEmptyMap()
				message.PutStr("tag", "Message")
				message.PutStr("content", "This is a log message!")
			},
		},
		{
			statement: `set(attributes["test"], RemoveXML("<Log id=\"1\"><Message>This is a log message!</Message></Log>", "/Log/Message"))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", `<Log id="1"></Log>`)
			},
		},
		{
			statement: `set(attributes["test"], Seconds(Duration("1m")))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutDouble("test", 60)
			},
		},
		{
			statement: `set(attributes["test"], SHA1("pass"))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "9d4e1e23bd5b727046a9e3b4b7db57bd8d6ee684")
			},
		},
		{
			statement: `set(attributes["test"], SHA256("pass"))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "d74ff0ee8da3b9806b18c877dbf29bbde50b5bd8e4dad7a3a725000feb82e8f1")
			},
		},
		{
			statement: `set(attributes["test"], SHA512("pass"))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "5b722b307fce6c944905d132691d5e4a2214b7fe92b738920eb3fce3a90420a19511c3010a0e7712b054daef5b57bad59ecbd93b3280f210578f547f4aed4d25")
			},
		},
		{
			statement: `set(attributes["test"], Sort(Split(attributes["flags"], "|"), "desc"))`,
			want: func(tCtx *ottllog.TransformContext) {
				s := tCtx.GetLogRecord().Attributes().PutEmptySlice("test")
				s.AppendEmpty().SetStr("C")
				s.AppendEmpty().SetStr("B")
				s.AppendEmpty().SetStr("A")
			},
		},
		{
			statement: `set(attributes["test"], Sort(Split(attributes["flags"], attributes["split_delimiter"]), "desc"))`,
			want: func(tCtx *ottllog.TransformContext) {
				s := tCtx.GetLogRecord().Attributes().PutEmptySlice("test")
				s.AppendEmpty().SetStr("C")
				s.AppendEmpty().SetStr("B")
				s.AppendEmpty().SetStr("A")
			},
		},
		{
			statement: `set(attributes["test"], Sort([true, false, false]))`,
			want: func(tCtx *ottllog.TransformContext) {
				s := tCtx.GetLogRecord().Attributes().PutEmptySlice("test")
				s.AppendEmpty().SetBool(false)
				s.AppendEmpty().SetBool(false)
				s.AppendEmpty().SetBool(true)
			},
		},
		{
			statement: `set(attributes["test"], Sort([3, 6, 9], "desc"))`,
			want: func(tCtx *ottllog.TransformContext) {
				s := tCtx.GetLogRecord().Attributes().PutEmptySlice("test")
				s.AppendEmpty().SetInt(9)
				s.AppendEmpty().SetInt(6)
				s.AppendEmpty().SetInt(3)
			},
		},
		{
			statement: `set(attributes["test"], Sort([Double(1.5), Double(10.2), Double(2.3), Double(0.5)]))`,
			want: func(tCtx *ottllog.TransformContext) {
				s := tCtx.GetLogRecord().Attributes().PutEmptySlice("test")
				s.AppendEmpty().SetDouble(0.5)
				s.AppendEmpty().SetDouble(1.5)
				s.AppendEmpty().SetDouble(2.3)
				s.AppendEmpty().SetDouble(10.2)
			},
		},
		{
			statement: `set(attributes["test"], Sort([Int(11), Double(2.2), Double(-1)]))`,
			want: func(tCtx *ottllog.TransformContext) {
				s := tCtx.GetLogRecord().Attributes().PutEmptySlice("test")
				s.AppendEmpty().SetDouble(-1)
				s.AppendEmpty().SetDouble(2.2)
				s.AppendEmpty().SetInt(11)
			},
		},
		{
			statement: `set(attributes["test"], Sort([false, Int(11), Double(2.2), "three"]))`,
			want: func(tCtx *ottllog.TransformContext) {
				s := tCtx.GetLogRecord().Attributes().PutEmptySlice("test")
				s.AppendEmpty().SetInt(11)
				s.AppendEmpty().SetDouble(2.2)
				s.AppendEmpty().SetBool(false)
				s.AppendEmpty().SetStr("three")
			},
		},
		{
			statement: `set(span_id, SpanID(0x0000000000000000))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().SetSpanID(pcommon.NewSpanIDEmpty())
			},
		},
		{
			statement: `set(span_id, SpanID("0102030405060708"))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().SetSpanID(pcommon.SpanID([8]byte{1, 2, 3, 4, 5, 6, 7, 8}))
			},
		},
		{
			statement: `set(attributes["test"], Split(attributes["flags"], "|"))`,
			want: func(tCtx *ottllog.TransformContext) {
				s := tCtx.GetLogRecord().Attributes().PutEmptySlice("test")
				s.AppendEmpty().SetStr("A")
				s.AppendEmpty().SetStr("B")
				s.AppendEmpty().SetStr("C")
			},
		},
		{
			statement: `set(attributes["test"], String("test"))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "test")
			},
		},
		{
			statement: `set(attributes["test"], String(attributes["http.method"]))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "get")
			},
		},
		{
			statement: `set(attributes["test"], String(span_id))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "[1,2,3,4,5,6,7,8]")
			},
		},
		{
			statement: `set(attributes["test"], String([1,2,3]))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "[1,2,3]")
			},
		},
		{
			statement: `set(attributes["test"], String(true))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "true")
			},
		},
		{
			statement: `set(attributes["test"], Substring("pass", 0, 2))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "pa")
			},
		},
		{
			statement: `set(attributes["test"], Substring("一二三", 0, 3, true))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "一")
			},
		},
		{
			statement: `set(attributes["test"], Substring("一二三", 0, 4, true))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "一")
			},
		},
		{
			statement: `set(attributes["test"], Substring("一二三", 0, 10, true))`,
			want:      func(*ottllog.TransformContext) {},
			errMsg:    "invalid range for substring function",
		},
		{
			statement: `set(trace_id, TraceID(0x00000000000000000000000000000000))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().SetTraceID(pcommon.NewTraceIDEmpty())
			},
		},
		{
			statement: `set(trace_id, TraceID("0102030405060708090a0b0c0d0e0f10"))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().SetTraceID(pcommon.TraceID([16]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}))
			},
		},
		{
			statement: `set(time, TruncateTime(time, Duration("1s")))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().SetTimestamp(pcommon.NewTimestampFromTime(TestLogTimestamp.AsTime().Truncate(time.Second)))
			},
		},
		{
			statement: `set(attributes["time"], FormatTime(time, "%Y-%m-%d"))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("time", "2020-02-11")
			},
		},
		{
			statement: `set(attributes["test"], "pass") where UnixMicro(time) > 0`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "pass")
			},
		},
		{
			statement: `set(attributes["test"], "pass") where UnixMilli(time) > 0`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "pass")
			},
		},
		{
			statement: `set(attributes["test"], "pass") where UnixNano(time) > 0`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "pass")
			},
		},
		{
			statement: `set(attributes["test"], "pass") where UnixSeconds(time) > 0`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "pass")
			},
		},
		{
			statement: `set(attributes["test"], "pass") where IsString(UUID())`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "pass")
			},
		},
		{
			statement: `set(attributes["test"], "pass") where IsString(UUIDv7())`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "pass")
			},
		},
		{
			statement: `set(attributes["test"], "\\")`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "\\")
			},
		},
		{
			statement: `set(attributes["test"], "\\\\")`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "\\\\")
			},
		},
		{
			statement: `set(attributes["test"], "\\\\\\")`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "\\\\\\")
			},
		},
		{
			statement: `set(attributes["test"], "\\\\\\\\")`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "\\\\\\\\")
			},
		},
		{
			statement: `set(attributes["test"], "\"")`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", `"`)
			},
		},
		{
			statement: `keep_keys(attributes["foo"], [Concat(["ba", "r"], "")])`,
			want: func(tCtx *ottllog.TransformContext) {
				// keep_keys should see two arguments
				m := tCtx.GetLogRecord().Attributes().PutEmptyMap("foo")
				m.PutStr("bar", "pass")
			},
		},
		{
			statement: `keep_keys(attributes["foo"], ["\\", "bar"])`,
			want: func(tCtx *ottllog.TransformContext) {
				// keep_keys should see two arguments
				m := tCtx.GetLogRecord().Attributes().PutEmptyMap("foo")
				m.PutStr("bar", "pass")
			},
		},
		{
			statement: `set(attributes["test"], UserAgent("curl/7.81.0"))`,
			want: func(tCtx *ottllog.TransformContext) {
				m := tCtx.GetLogRecord().Attributes().PutEmptyMap("test")
				m.PutStr("user_agent.original", "curl/7.81.0")
				m.PutStr("user_agent.name", "curl")
				m.PutStr("user_agent.version", "7.81.0")
				m.PutStr("os.name", "Other")
			},
		},
		{
			statement: `set(attributes["test"], SliceToMap(attributes["things"], ["name"]))`,
			want: func(tCtx *ottllog.TransformContext) {
				m := tCtx.GetLogRecord().Attributes().PutEmptyMap("test")
				thing1 := m.PutEmptyMap("foo")
				thing1.PutStr("name", "foo")
				thing1.PutInt("value", 2)

				thing2 := m.PutEmptyMap("bar")
				thing2.PutStr("name", "bar")
				thing2.PutInt("value", 5)
			},
		},
		{
			statement: `set(attributes["test"], SliceToMap(attributes["things"]))`,
			want: func(tCtx *ottllog.TransformContext) {
				m := tCtx.GetLogRecord().Attributes().PutEmptyMap("test")
				thing1 := m.PutEmptyMap("0")
				thing1.PutStr("name", "foo")
				thing1.PutInt("value", 2)

				thing2 := m.PutEmptyMap("1")
				thing2.PutStr("name", "bar")
				thing2.PutInt("value", 5)
			},
		},
		{
			statement: `set(attributes["test"], SliceToMap(attributes["things"], ["name"], ["value"]))`,
			want: func(tCtx *ottllog.TransformContext) {
				m := tCtx.GetLogRecord().Attributes().PutEmptyMap("test")
				m.PutInt("foo", 2)
				m.PutInt("bar", 5)
			},
		},
		{
			statement: `set(attributes["test"], SliceToMap(attributes["primitiveValuesSlice"]))`,
			want: func(tCtx *ottllog.TransformContext) {
				m := tCtx.GetLogRecord().Attributes().PutEmptyMap("test")
				m.PutStr("0", "value1")
				m.PutInt("1", 42)
				m.PutBool("2", true)
			},
		},
		{
			statement: `set(attributes["test"], SliceToMap(attributes["things"], ["nonexistent_key"], ["value"]))`,
			wantErr:   true,
			want:      func(*ottllog.TransformContext) {},
			errMsg:    "could not extract key from element",
		},
		{
			statement: `set(attributes["test"], SliceToMap(attributes["things"], ["name"], ["nonexistent_value"]))`,
			wantErr:   true,
			want:      func(*ottllog.TransformContext) {},
			errMsg:    "provided object does not contain the path",
		},
		{
			statement: `set(attributes["test"], SliceToMap([{"name": "k", "v": "1"}], ["name"]))`,
			want: func(tCtx *ottllog.TransformContext) {
				m := tCtx.GetLogRecord().Attributes().PutEmptyMap("test").PutEmptyMap("k")
				m.PutStr("name", "k")
				m.PutStr("v", "1")
			},
		},
		{
			statement: `set(attributes["test"], {ToUpperCase("key"): "value", attributes["http.method"]: 1})`,
			want: func(tCtx *ottllog.TransformContext) {
				m := tCtx.GetLogRecord().Attributes().PutEmptyMap("test")
				m.PutStr("KEY", "value")
				m.PutInt("get", 1)
			},
		},
		{
			statement: `set(attributes["test"], {attributes["int_value"]: 1})`,
			wantErr:   true,
			want:      func(*ottllog.TransformContext) {},
			errMsg:    "map key must evaluate to a string",
		},
		{
			statement: `set(attributes["test"], {"list":[{"foo":"bar"}]})`,
			want: func(tCtx *ottllog.TransformContext) {
				m := tCtx.GetLogRecord().Attributes().PutEmptyMap("test")
				m2 := m.PutEmptySlice("list").AppendEmpty().SetEmptyMap()
				m2.PutStr("foo", "bar")
			},
		},
		{
			statement: `set(attributes["test"], {"k": [attributes["things"]]})`,
			want: func(tCtx *ottllog.TransformContext) {
				attrs := tCtx.GetLogRecord().Attributes()
				things := pcommon.NewSlice()
				if v, ok := attrs.Get("things"); ok {
					v.Slice().CopyTo(things)
				}
				things.CopyTo(attrs.PutEmptyMap("test").PutEmptySlice("k").AppendEmpty().SetEmptySlice())
			},
		},
		{
			statement: `set(attributes["test"], {"k": attributes["things"]})`,
			want: func(tCtx *ottllog.TransformContext) {
				attrs := tCtx.GetLogRecord().Attributes()
				things := pcommon.NewSlice()
				if v, ok := attrs.Get("things"); ok {
					v.Slice().CopyTo(things)
				}
				things.CopyTo(attrs.PutEmptyMap("test").PutEmptySlice("k"))
			},
		},
		{
			statement: `set(attributes["test"], {"k": Split("a,b", ",")})`,
			want: func(tCtx *ottllog.TransformContext) {
				s := tCtx.GetLogRecord().Attributes().PutEmptyMap("test").PutEmptySlice("k")
				s.AppendEmpty().SetStr("a")
				s.AppendEmpty().SetStr("b")
			},
		},
		{
			statement: `set(attributes["test"], {"k": [{"m": Split("a,b", ",")}]})`,
			want: func(tCtx *ottllog.TransformContext) {
				s := tCtx.GetLogRecord().Attributes().PutEmptyMap("test").PutEmptySlice("k").AppendEmpty().SetEmptyMap().PutEmptySlice("m")
				s.AppendEmpty().SetStr("a")
				s.AppendEmpty().SetStr("b")
			},
		},
		{
			statement: `set(attributes["test"], {"k": [[Split("a,b", ",")]]})`,
			want: func(tCtx *ottllog.TransformContext) {
				s := tCtx.GetLogRecord().Attributes().PutEmptyMap("test").PutEmptySlice("k").AppendEmpty().SetEmptySlice().AppendEmpty().SetEmptySlice()
				s.AppendEmpty().SetStr("a")
				s.AppendEmpty().SetStr("b")
			},
		},
		{
			statement: `set(attributes["test"], {"k": TypedSlice("bool"), "n": [{"m": [TypedSlice("bool")]}]})`,
			want: func(tCtx *ottllog.TransformContext) {
				m := tCtx.GetLogRecord().Attributes().PutEmptyMap("test")
				s := m.PutEmptySlice("k")
				s.AppendEmpty().SetBool(true)
				s.AppendEmpty().SetBool(false)
				s = m.PutEmptySlice("n").AppendEmpty().SetEmptyMap().PutEmptySlice("m").AppendEmpty().SetEmptySlice()
				s.AppendEmpty().SetBool(true)
				s.AppendEmpty().SetBool(false)
			},
		},
		{
			statement: `set(attributes["test"], {"k": TypedSlice("int64"), "n": [{"m": [TypedSlice("int64")]}]})`,
			want: func(tCtx *ottllog.TransformContext) {
				m := tCtx.GetLogRecord().Attributes().PutEmptyMap("test")
				s := m.PutEmptySlice("k")
				s.AppendEmpty().SetInt(1)
				s.AppendEmpty().SetInt(2)
				s = m.PutEmptySlice("n").AppendEmpty().SetEmptyMap().PutEmptySlice("m").AppendEmpty().SetEmptySlice()
				s.AppendEmpty().SetInt(1)
				s.AppendEmpty().SetInt(2)
			},
		},
		{
			statement: `set(attributes["test"], {"k": TypedSlice("float64"), "n": [{"m": [TypedSlice("float64")]}]})`,
			want: func(tCtx *ottllog.TransformContext) {
				m := tCtx.GetLogRecord().Attributes().PutEmptyMap("test")
				s := m.PutEmptySlice("k")
				s.AppendEmpty().SetDouble(1.5)
				s.AppendEmpty().SetDouble(2.5)
				s = m.PutEmptySlice("n").AppendEmpty().SetEmptyMap().PutEmptySlice("m").AppendEmpty().SetEmptySlice()
				s.AppendEmpty().SetDouble(1.5)
				s.AppendEmpty().SetDouble(2.5)
			},
		},
		{
			statement: `set(attributes["test"], {"k": [[{"a": "1"}]]})`,
			want: func(tCtx *ottllog.TransformContext) {
				m := tCtx.GetLogRecord().Attributes().PutEmptyMap("test")
				m.PutEmptySlice("k").AppendEmpty().SetEmptySlice().AppendEmpty().SetEmptyMap().PutStr("a", "1")
			},
		},
		{
			statement: `set(attributes["test"], {"k": [attributes["foo"], attributes["array"], {"a": "1"}, "lit", 1]})`,
			want: func(tCtx *ottllog.TransformContext) {
				attrs := tCtx.GetLogRecord().Attributes()
				foo, _ := attrs.Get("foo")
				arr, _ := attrs.Get("array")
				fooCopy := pcommon.NewMap()
				foo.Map().CopyTo(fooCopy)
				arrCopy := pcommon.NewSlice()
				arr.Slice().CopyTo(arrCopy)
				l := attrs.PutEmptyMap("test").PutEmptySlice("k")
				fooCopy.CopyTo(l.AppendEmpty().SetEmptyMap())
				arrCopy.CopyTo(l.AppendEmpty().SetEmptySlice())
				l.AppendEmpty().SetEmptyMap().PutStr("a", "1")
				l.AppendEmpty().SetStr("lit")
				l.AppendEmpty().SetInt(1)
			},
		},
		{
			statement: `set(attributes, {"list":[{"foo":"bar"}]})`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().Clear()
				m2 := tCtx.GetLogRecord().Attributes().PutEmptySlice("list").AppendEmpty().SetEmptyMap()
				m2.PutStr("foo", "bar")
			},
		},
		{
			statement: `set(attributes["arr"], [{"list":[{"foo":"bar"}]}, {"bar":"baz"}])`,
			want: func(tCtx *ottllog.TransformContext) {
				arr := tCtx.GetLogRecord().Attributes().PutEmptySlice("arr")
				arr.AppendEmpty().SetEmptyMap().PutEmptySlice("list").AppendEmpty().SetEmptyMap().PutStr("foo", "bar")
				arr.AppendEmpty().SetEmptyMap().PutStr("bar", "baz")
			},
		},
		{
			statement: `set(attributes["test"], IsList([{"list":[{"foo":"bar"}]}, {"bar":"baz"}]))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutBool("test", true)
			},
		},
		{
			statement: `set(attributes["test"], IsMap({"list":[{"foo":"bar"}]}))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutBool("test", true)
			},
		},
		{
			statement: `set(attributes["test"], Len([{"list":[{"foo":"bar"}]}, {"bar":"baz"}]))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutInt("test", 2)
			},
		},
		{
			statement: `set(
	attributes["test"],
	ParseSeverity(severity_number,
		{
			"error":[
				{"equals": ["err"]},
                {"range": { "min": 3, "max": 4 }}
			],
			"info":[
                {"range": { "min": 1, "max": 2 }}
			],
		}
	))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "info")
			},
		},
		{
			statement: `set(attributes["list"], Sort(Keys({"foo": "bar", "baz": "foo"})))`,
			want: func(tCtx *ottllog.TransformContext) {
				attributes := tCtx.GetLogRecord().Attributes().PutEmptySlice("list")
				attributes.AppendEmpty().SetStr("baz")
				attributes.AppendEmpty().SetStr("foo")
			},
		},
		{
			statement: `set(attributes["indexof"], Index("opentelemetry", "telemetry"))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutInt("indexof", 4)
			},
		},
		{
			statement: `set(attributes["indexof"], Index(attributes["slices"], "name"))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutInt("indexof", -1)
			},
		},
		{
			statement: `set(attributes["indexof"], Index(attributes["slices"], "slice2"))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutInt("indexof", 1)
			},
		},
		{
			// slice contains a map
			statement: `set(attributes["indexof"], Index(attributes["slices"], attributes["slices"][2]))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutInt("indexof", 2)
			},
		},
		{
			statement: `set(attributes["test"], XXH3("hello world"))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "d447b1ea40e6988b")
			},
		},
		{
			statement: `set(attributes["test"], XXH128("hello world"))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "df8d09e93f874900a99b8775cc15b6c7")
			},
		},
		{
			statement: `set(attributes["test"], Bool(1))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutBool("test", true)
			},
		},
		{
			statement: `set(attributes["test"], Bool("1"))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutBool("test", true)
			},
		},
		{
			statement: `set(attributes["test"], Bool(true))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutBool("test", true)
			},
		},
		{
			statement: `set(attributes["test"], Bool("true"))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutBool("test", true)
			},
		},
		{
			statement: `set(attributes["in_cidr"], IsInCIDR(attributes["server.ip"], ["192.168.0.0/16"]))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutBool("in_cidr", true)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.statement, func(t *testing.T) {
			logStatements, err := parseStatementWithAndWithoutPathContext(tt.statement)
			require.NoError(t, err)

			for _, statement := range logStatements {
				tCtx := constructLogTransformContext()
				_, _, err = statement.Execute(t.Context(), tCtx)
				if tt.errMsg == "" {
					require.NoError(t, err)
				} else {
					assert.ErrorContains(t, err, tt.errMsg)
				}

				exTCtx := constructLogTransformContext()
				tt.want(exTCtx)

				require.NoError(t, plogtest.CompareResourceLogs(newResourceLogs(exTCtx), newResourceLogs(tCtx)))
				tCtx.Close()
				exTCtx.Close()
			}
		})
	}
}

func Test_e2e_ottl_features(t *testing.T) {
	tests := []struct {
		name      string
		statement string
		want      func(tCtx *ottllog.TransformContext)
	}{
		{
			name:      "where clause",
			statement: `set(attributes["test"], "pass") where body == "operationB"`,
			want:      func(*ottllog.TransformContext) {},
		},
		{
			name:      "reach upwards",
			statement: `set(attributes["test"], "pass") where resource.attributes["host.name"] == "localhost"`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "pass")
			},
		},
		{
			name:      "where clause with dynamic indexing",
			statement: `set(attributes["foo"], "bar") where attributes[attributes["flags"]] != nil`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("foo", "bar")
			},
		},
		{
			name:      "Using enums",
			statement: `set(severity_number, SEVERITY_NUMBER_TRACE2) where severity_number == SEVERITY_NUMBER_TRACE`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().SetSeverityNumber(2)
			},
		},
		{
			name:      "Using HasPrefix",
			statement: `set(attributes["test"], "pass") where HasPrefix(body, "operation")`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "pass")
			},
		},
		{
			name:      "Using HasPrefix with dynamic prefix",
			statement: `set(attributes["test"], "pass") where HasPrefix(body, attributes["dynamicprefix"])`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "pass")
			},
		},
		{
			name:      "Using HasSuffix",
			statement: `set(attributes["test"], "pass") where HasSuffix(body, "tionA")`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "pass")
			},
		},
		{
			name:      "Using HasSuffix with dynamic suffix",
			statement: `set(attributes["test"], "pass") where HasSuffix(body, attributes["dynamicsuffix"])`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "pass")
			},
		},
		{
			name:      "Using hex",
			statement: `set(attributes["test"], "pass") where trace_id == TraceID(0x0102030405060708090a0b0c0d0e0f10)`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "pass")
			},
		},
		{
			name:      "where clause without comparator",
			statement: `set(attributes["test"], "pass") where IsMatch(body, "operation[AC]")`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "pass")
			},
		},
		{
			name:      "where clause without comparator dynamic pattern",
			statement: `set(attributes["test"], "pass") where IsMatch(body, Concat(["operation", "[AC]"], ""))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "pass")
			},
		},
		{
			name:      "where clause with Converter return value",
			statement: `set(attributes["test"], "pass") where body == Concat(["operation", "A"], "")`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "pass")
			},
		},
		{
			name:      "composing functions",
			statement: `merge_maps(attributes, ParseJSON("{\"json_test\":\"pass\"}"), "insert") where body == "operationA"`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("json_test", "pass")
			},
		},
		{
			name:      "where clause with ContainsValue return value",
			statement: `set(attributes["test"], "pass") where ContainsValue(["hello", "world"], "hello")`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "pass")
			},
		},
		{
			name:      "where clause with ContainsValue ints return value",
			statement: `set(attributes["test"], "pass") where ContainsValue([1, 2, 3, 4], 4)`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "pass")
			},
		},
		{
			name:      "where clause with ContainsValue floats return value",
			statement: `set(attributes["test"], "pass") where ContainsValue([1.1, 2.2, 3.3, 4.4], 4.4)`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "pass")
			},
		},
		{
			name:      "where clause with ContainsValue list literal containing a map",
			statement: `set(attributes["test"], "pass") where ContainsValue([{"a": "1"}], {"a": "1"})`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "pass")
			},
		},
		{
			name:      `set attribute when tag "staging" is in tags attributes slice using ContainsValue`,
			statement: `set(attributes["staging"], "true") where ContainsValue(attributes["foo"]["slice"], "val")`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("staging", "true")
			},
		},
		{
			name:      "complex indexing found",
			statement: `set(attributes["test"], attributes["foo"]["bar"])`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "pass")
			},
		},
		{
			name:      "complex indexing not found",
			statement: `set(attributes["test"], attributes["metadata"]["uid"])`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutEmpty("test")
			},
		},
		{
			name:      "map value",
			statement: `set(body, {"_raw": body, "test": {"result": attributes["foo"]["bar"], "time": UnixNano(time)}})`,
			want: func(tCtx *ottllog.TransformContext) {
				originalBody := tCtx.GetLogRecord().Body().AsString()
				mapValue := tCtx.GetLogRecord().Body().SetEmptyMap()
				mapValue.PutStr("_raw", originalBody)
				mv1 := mapValue.PutEmptyMap("test")
				mv1.PutStr("result", "pass")
				mv1.PutInt("time", 1581452772000000321)
			},
		},
		{
			name:      "map value as input to function",
			statement: `set(attributes["isMap"], IsMap({"foo": {"bar": "baz", "test": "pass"}}))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutBool("isMap", true)
			},
		},
		{
			name:      "extract value from Split function result slice of type []string",
			statement: `set(attributes["my.environment.2"], Split(resource.attributes["host.name"],"h")[1])`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("my.environment.2", "ost")
			},
		},
		{
			name:      "compare Split results of uncomparable type []string",
			statement: `set(attributes["test"], "pass") where Split(attributes["flags"], "|") == Split(attributes["flags"], "|")`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "pass")
			},
		},
		{
			name:      "compare Split result with an OTTL list literal",
			statement: `set(attributes["test"], "pass") where Split(attributes["flags"], "|") == ["A", "B", "C"]`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "pass")
			},
		},
		{
			name:      "compare a slice attribute with Split results",
			statement: `set(attributes["test"], "pass") where attributes["array"] == Split("looong", "|") and Split("different", "|") != attributes["array"]`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "pass")
			},
		},
		{
			name:      "compare unequal lengths in both directions",
			statement: `set(attributes["test"], "pass") where attributes["array"] != [] and [] != attributes["array"]`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "pass")
			},
		},
		{
			name:      "compare an attribute nested in a list literal",
			statement: `set(attributes["test"], "pass") where [attributes["array"]] == [["looong"]]`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "pass")
			},
		},
		{
			name:      "compare a nested Split result with a literal",
			statement: `set(attributes["test"], "pass") where [Split(attributes["flags"], "|")] == [["A", "B", "C"]]`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "pass")
			},
		},
		{
			name:      "preserve integer and double element types in sorted lists",
			statement: `set(attributes["test"], "pass") where Sort([2, 1]) == [1, 2] and [1] != [1.0]`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "pass")
			},
		},
		{
			name:      "map value with nil",
			statement: `set(body, {"value": nil})`,
			want: func(tCtx *ottllog.TransformContext) {
				mapValue := tCtx.GetLogRecord().Body().SetEmptyMap()
				mapValue.PutEmpty("value")
			},
		},
		{
			name:      "map value with quoted nil",
			statement: `set(body, {"value": "nil"})`,
			want: func(tCtx *ottllog.TransformContext) {
				mapValue := tCtx.GetLogRecord().Body().SetEmptyMap()
				mapValue.PutStr("value", "nil")
			},
		},
		{
			name:      "slice with nil and quoted nil",
			statement: `set(attributes["test"], [nil, "nil", nil])`,
			want: func(tCtx *ottllog.TransformContext) {
				arr := tCtx.GetLogRecord().Attributes().PutEmptySlice("test")
				arr.AppendEmpty() // nil
				arr.AppendEmpty().SetStr("nil")
				arr.AppendEmpty() // nil
			},
		},
		{
			name:      "where clause with nil",
			statement: `set(attributes["test"], "pass") where attributes["non_exiting_attrs"] == nil`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "pass")
			},
		},
		{
			name:      "where clause with quoted nil",
			statement: `set(attributes["test"], "pass") where attributes["nil_string"] == "nil"`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "pass")
			},
		},
		{
			statement: `set(attributes["test"], CommunityID("123.124.125.126", 12345, "55.56.57.58", 80, "TCP", 0))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "1:9qr9Z1LViXcNwtLVOHZ3CL8MlyM=")
			},
		},
		{
			statement: `set(attributes["test"], CommunityID("123.124.125.126", 12345, "55.56.57.58", 80, "UDP", 1))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "1:1viZaClxhTkWejXjxmQXaZzI8F4=")
			},
		},
		{
			statement: `set(attributes["test"], CommunityID("123.124.125.126", 12345, "55.56.57.58", 80, "ICMP", 9))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "1:7tb0A6iknoFJCZmtLXkvScm21Ss=")
			},
		},
		{
			statement: `set(attributes["test"], CommunityID("123.124.125.126", 12345, "55.56.57.58", 80, "ICMP6", 10))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "1:D7dVM6HJooFwvHhLnrMrNMw/UR4=")
			},
		},
		{
			statement: `set(attributes["test"], CommunityID("123.124.125.126", 12345, "55.56.57.58", 80, "RSVP", 11))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "1:cEVbY6jymDAKgyIU4UqMu0WQHTI=")
			},
		},
		{
			statement: `set(attributes["test"], CommunityID("123.124.125.126", 12345, "55.56.57.58", 80, "SCTP", 12))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "1:4KOPjy2bsV43uY/mf4HtwyZkwqM=")
			},
		},
		{
			statement: `set(attributes["test"], Split("fail|pass", "|")[Int("1")])`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "pass")
			},
		},
		{
			statement: `set(attributes["test"], Split("pass|fail", "|")[attributes["int_value"]])`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "pass")
			},
		},

		{
			statement: `set(attributes["test"], SliceToMap(["fail", "pass"])[String("1")])`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "pass")
			},
		},
		{
			statement: `set(attributes["test"], SliceToMap(["pass", "fail"])[attributes["int_value_str"]])`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutStr("test", "pass")
			},
		},
		{
			statement: `set(attributes["test"], SliceGetter([1,"two"]))`,
			want: func(tCtx *ottllog.TransformContext) {
				sl := tCtx.GetLogRecord().Attributes().PutEmptySlice("test")
				sl.AppendEmpty().SetStr("1")
				sl.AppendEmpty().SetStr("two")
			},
		},
		{
			statement: `set(attributes["test"], SliceGetter([], ["scalar","values"]))`,
			want: func(tCtx *ottllog.TransformContext) {
				sl := tCtx.GetLogRecord().Attributes().PutEmptySlice("test")
				sl.AppendEmpty().SetStr("scalar")
				sl.AppendEmpty().SetStr("values")
			},
		},
		{
			statement: `set(attributes["test"], SliceGetter([attributes["int_value"], 1, "two"]))`,
			want: func(tCtx *ottllog.TransformContext) {
				sl := tCtx.GetLogRecord().Attributes().PutEmptySlice("test")
				sl.AppendEmpty().SetStr("0")
				sl.AppendEmpty().SetStr("1")
				sl.AppendEmpty().SetStr("two")
			},
		},
		{
			statement: `set(attributes["test"], SliceGetter(attributes["primitiveValuesSlice"]))`,
			want: func(tCtx *ottllog.TransformContext) {
				sl := tCtx.GetLogRecord().Attributes().PutEmptySlice("test")
				sl.AppendEmpty().SetStr("value1")
				sl.AppendEmpty().SetStr("42")
				sl.AppendEmpty().SetStr("true")
			},
		},
		{
			statement: `set(attributes["test"], SliceGetter(Split("A|B|C", "|")))`,
			want: func(tCtx *ottllog.TransformContext) {
				sl := tCtx.GetLogRecord().Attributes().PutEmptySlice("test")
				sl.AppendEmpty().SetStr("A")
				sl.AppendEmpty().SetStr("B")
				sl.AppendEmpty().SetStr("C")
			},
		},
		{
			statement: `set(attributes["test"], SliceGetter(nil))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutEmptySlice("test")
			},
		},
		{
			statement: `set(attributes["test"], SliceGetter(attributes["empty_value"]))`,
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutEmptySlice("test")
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.statement, func(t *testing.T) {
			logStatements, err := parseStatementWithAndWithoutPathContext(tt.statement)
			require.NoError(t, err)

			for _, statement := range logStatements {
				tCtx := constructLogTransformContext()
				_, _, err = statement.Execute(t.Context(), tCtx)
				require.NoError(t, err)

				exTCtx := constructLogTransformContext()
				tt.want(exTCtx)

				require.NoError(t, plogtest.CompareResourceLogs(newResourceLogs(exTCtx), newResourceLogs(tCtx)))
				tCtx.Close()
				exTCtx.Close()
			}
		})
	}
}

func Test_e2e_ottl_statement_sequence(t *testing.T) {
	tests := []struct {
		name       string
		statements []string
		want       func(tCtx *ottllog.TransformContext)
	}{
		{
			name: "clear primitive types",
			statements: []string{
				`set(attributes["int_val"], 42)`,
				`set(attributes["double_val"], 3.14)`,
				`set(attributes["bool_val"], true)`,
				`clear(attributes["int_val"])`,
				`clear(attributes["double_val"])`,
				`clear(attributes["bool_val"])`,
			},
			want: func(tCtx *ottllog.TransformContext) {
				tCtx.GetLogRecord().Attributes().PutInt("int_val", 0)
				tCtx.GetLogRecord().Attributes().PutDouble("double_val", 0.0)
				tCtx.GetLogRecord().Attributes().PutBool("bool_val", false)
			},
		},
		{
			name: "delete key of map literal",
			statements: []string{
				`set(attributes["test"], {"foo":"bar", "list":[{"test":"hello"}]})`,
				`delete_key(attributes["test"], "foo")`,
			},
			want: func(tCtx *ottllog.TransformContext) {
				m := tCtx.GetLogRecord().Attributes().PutEmptyMap("test")
				m.PutEmptySlice("list").AppendEmpty().SetEmptyMap().PutStr("test", "hello")
			},
		},
		{
			name: "delete key of map literal dynamic",
			statements: []string{
				`set(attributes["test"], {"foo":"bar", "list":[{"test":"hello"}]})`,
				`set(attributes["dynamic_key"], "foo")`,
				`delete_key(attributes["test"], attributes["dynamic_key"])`,
			},
			want: func(tCtx *ottllog.TransformContext) {
				m := tCtx.GetLogRecord().Attributes().PutEmptyMap("test")
				m.PutEmptySlice("list").AppendEmpty().SetEmptyMap().PutStr("test", "hello")
				tCtx.GetLogRecord().Attributes().PutStr("dynamic_key", "foo")
			},
		},
		{
			name: "delete matching keys of map literal",
			statements: []string{
				`set(attributes["test"], {"foo":"bar", "list":[{"test":"hello"}]})`,
				`delete_matching_keys(attributes["test"], ".*oo")`,
			},
			want: func(tCtx *ottllog.TransformContext) {
				m := tCtx.GetLogRecord().Attributes().PutEmptyMap("test")
				m.PutEmptySlice("list").AppendEmpty().SetEmptyMap().PutStr("test", "hello")
			},
		},
		{
			name: "delete matching keys of map literal dynamic",
			statements: []string{
				`set(attributes["test"], {"foo":"bar", "list":[{"test":"hello"}]})`,
				`delete_matching_keys(attributes["test"], Concat([".*", "oo"], ""))`,
			},
			want: func(tCtx *ottllog.TransformContext) {
				m := tCtx.GetLogRecord().Attributes().PutEmptyMap("test")
				m.PutEmptySlice("list").AppendEmpty().SetEmptyMap().PutStr("test", "hello")
			},
		},
		{
			name: "keep matching keys of map literal",
			statements: []string{
				`set(attributes["test"], {"foo":"bar", "list":[{"test":"hello"}]})`,
				`keep_matching_keys(attributes["test"], ".*ist")`,
			},
			want: func(tCtx *ottllog.TransformContext) {
				m := tCtx.GetLogRecord().Attributes().PutEmptyMap("test")
				m.PutEmptySlice("list").AppendEmpty().SetEmptyMap().PutStr("test", "hello")
			},
		},
		{
			name: "flatten map literal",
			statements: []string{
				`set(attributes["test"], {"foo":"bar", "list":[{"test":"hello"}]})`,
				`flatten(attributes["test"])`,
			},
			want: func(tCtx *ottllog.TransformContext) {
				m := tCtx.GetLogRecord().Attributes().PutEmptyMap("test")
				m.PutStr("foo", "bar")
				m.PutStr("list.0.test", "hello")
			},
		},
		{
			name: "keep keys from cache slice",
			statements: []string{
				`set(cache["x"], ["flags"])`,
				`keep_keys(attributes, cache["x"])`,
			},
			want: func(tCtx *ottllog.TransformContext) {
				attributes := tCtx.GetLogRecord().Attributes()
				attributes.Clear()
				attributes.PutStr("flags", "A|B|C")
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tCtx := constructLogTransformContext()

			for _, statement := range tt.statements {
				logStatements, err := parseStatementWithAndWithoutPathContext(statement)
				require.NoError(t, err)

				for _, s := range logStatements {
					_, _, err = s.Execute(t.Context(), tCtx)
					require.NoError(t, err)
				}
			}

			exTCtx := constructLogTransformContext()
			tt.want(exTCtx)

			require.NoError(t, plogtest.CompareResourceLogs(newResourceLogs(exTCtx), newResourceLogs(tCtx)))
			tCtx.Close()
			exTCtx.Close()
		})
	}
}

func Test_e2e_ottl_value_expressions(t *testing.T) {
	tests := []struct {
		name      string
		statement string
		want      func() any
	}{
		{
			name:      "string literal",
			statement: `"foo"`,
			want: func() any {
				return "foo"
			},
		},
		{
			name:      "attribute value",
			statement: `resource.attributes["host.name"]`,
			want: func() any {
				return "localhost"
			},
		},
		{
			name:      "accessing enum",
			statement: `SEVERITY_NUMBER_TRACE`,
			want: func() any {
				return int64(1)
			},
		},
		{
			name:      "Using converter",
			statement: `TraceID(0x0102030405060708090a0b0c0d0e0f10)`,
			want: func() any {
				return pcommon.TraceID{0x1, 0x2, 0x3, 0x4, 0x5, 0x6, 0x7, 0x8, 0x9, 0xa, 0xb, 0xc, 0xd, 0xe, 0xf, 0x10}
			},
		},
		{
			name:      "Adding results of two converter operations",
			statement: `Len(attributes) + Len(attributes)`,
			want: func() any {
				return int64(28)
			},
		},
		{
			name:      "Nested converter operations",
			statement: `Hex(Len(attributes) + Len(attributes))`,
			want: func() any {
				return "000000000000001c"
			},
		},
		{
			name:      "return map type 1",
			statement: `attributes["foo"]`,
			want: func() any {
				m := pcommon.NewMap()
				_ = m.FromRaw(map[string]any{
					"bar": "pass",
				})
				return m
			},
		},
		{
			name:      "return map type 2",
			statement: `attributes["foo2"]`,
			want: func() any {
				m := pcommon.NewMap()
				_ = m.FromRaw(map[string]any{
					"slice": []any{
						"val",
					},
				})
				return m
			},
		},
		{
			name:      "return map type 3",
			statement: `attributes["foo3"]`,
			want: func() any {
				m := pcommon.NewMap()
				_ = m.FromRaw(map[string]any{
					"nested": map[string]any{
						"test": "pass",
					},
				})
				return m
			},
		},
		{
			name:      "return list",
			statement: `attributes["things"]`,
			want: func() any {
				s := pcommon.NewSlice()
				_ = s.FromRaw([]any{
					map[string]any{"name": "foo"},
					map[string]any{"name": "bar"},
				})
				return s
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.statement, func(t *testing.T) {
			settings := componenttest.NewNopTelemetrySettings()
			logParser, err := ottllog.NewParser(ottlfuncs.StandardFuncs[*ottllog.TransformContext](), settings)
			require.NoError(t, err)
			valueExpr, err := logParser.ParseValueExpression(tt.statement)
			require.NoError(t, err)

			tCtx := constructLogTransformContextValueExpressions()
			val, err := valueExpr.Eval(t.Context(), tCtx)
			tCtx.Close()
			require.NoError(t, err)

			assert.Equal(t, tt.want(), val)
		})
	}
}

func Test_e2e_lambda_expression(t *testing.T) {
	t.Cleanup(testutil.SetFeatureGateForTest(t, metadata.OttlFunctionsEnableLambdaFeatureGate, true))

	wantValue := func(val any) func(tCtx *ottllog.TransformContext) any {
		return func(*ottllog.TransformContext) any {
			return val
		}
	}

	tests := []struct {
		name         string
		statement    string
		condition    string
		expression   string
		want         func(tCtx *ottllog.TransformContext) any
		wantParseErr string
		wantErr      string
	}{
		{
			name:       "returns parameter as-is",
			expression: `TestEval((value) => value, ["hello lambda"])`,
			want:       wantValue("hello lambda"),
		},
		{
			name:       "body with true boolean literal",
			expression: `TestEval(() => true, [])`,
			want:       wantValue(true),
		},
		{
			name:       "body with false boolean literal",
			expression: `TestEval(() => false, [])`,
			want:       wantValue(false),
		},
		{
			name:       "body with nil literal",
			expression: `TestEval(() => nil, [])`,
			want:       wantValue(nil),
		},
		{
			name:       "indexes nested slice parameter",
			expression: `TestEval((value) => value[1][1], [["first", ["second", "third"]]])`,
			want:       wantValue("third"),
		},
		{
			name:       "indexes nested map parameter",
			expression: `TestEval((value) => value["one"]["two"], [{"one":{"two":2}}])`,
			want:       wantValue(int64(2)),
		},
		{
			name:       "indexes nested mixed nested parameter",
			expression: `TestEval((value) => value["one"]["two"][0], [{"one":{"two":[2]}}])`,
			want:       wantValue(int64(2)),
		},
		{
			name:       "indexed lambda param in comparison",
			expression: `TestEval((a) => a["key"] == "expected", [{"key":"expected"}])`,
			want:       wantValue(true),
		},
		{
			name:       "boolean expression body",
			expression: `TestEval((a, b) => a == b, ["same value", "same value"])`,
			want:       wantValue(true),
		},
		{
			name:       "boolean expression body starting with converter",
			expression: `TestEval((a, b) => IsString(a) and a == b, ["value", "value"])`,
			want:       wantValue(true),
		},
		{
			name:       "boolean expression body with OR operation",
			expression: `TestEval((a) => a != a or IsString(a), ["value"])`,
			want:       wantValue(true),
		},
		{
			name:       "value body with negation operator",
			expression: `TestEval((a, b) => -Len(a) + -b, ["value", 2])`,
			want:       wantValue(int64(-7)),
		},
		{
			name:       "converter with Add operation",
			expression: `TestEval((a) => Len(a) + 1, ["value"])`,
			want:       wantValue(int64(6)),
		},
		{
			name:       "converter with Sub operation",
			expression: `TestEval((a) => Len(a) - 1, ["value"])`,
			want:       wantValue(int64(4)),
		},
		{
			name:       "converter with Div operation",
			expression: `TestEval((a) => Len(a) / 2.0, ["value"])`,
			want:       wantValue(2.5),
		},
		{
			name:       "converter with Mult operation",
			expression: `TestEval((a) => Len(a) * 2, ["value"])`,
			want:       wantValue(int64(10)),
		},
		{
			name:       "math between converter in sub-expression",
			expression: `TestEval((a) => (Len(a) + 1) * 2, ["value"])`,
			want:       wantValue(int64(12)),
		},
		{
			name:       "math between two lambda params",
			expression: `TestEval((a, b) => a + b, [1, 2])`,
			want:       wantValue(int64(3)),
		},
		{
			name:       "converter with Comparison operation",
			expression: `TestEval((a) => Len(a) == 5, ["value"])`,
			want:       wantValue(true),
		},
		{
			name:       "math expression inside a comparison inside a lambda",
			expression: `TestEval((a) => Len(a) + 1 == 6, ["value"])`,
			want:       wantValue(true),
		},
		{
			name:       "converter with Not operation",
			expression: `TestEval((a) => not IsInt(a), ["value"])`,
			want:       wantValue(true),
		},
		{
			name:       "negated parenthesized sub-expression",
			expression: `TestEval((a, b) => not (a == b), ["a", "b"])`,
			want:       wantValue(true),
		},
		{
			name:       "parenthesized boolean sub-expressions with and",
			expression: `TestEval((a) => (a == "x") and (a != "y"), ["x"])`,
			want:       wantValue(true),
		},
		{
			name:       "standalone converter body",
			expression: `TestEval((a) => Len(a), ["value"])`,
			want:       wantValue(int64(5)),
		},
		{
			name:       "standalone boolean converter body",
			expression: `TestEval((a) => IsString(a), ["value"])`,
			want:       wantValue(true),
		},
		{
			name:       "nested lambdas sees outer bindings",
			expression: `TestEval((a, b, c) => TestEval((d) => Concat([a, b, c, d], "-"), ["d"]), ["a", "b", "c"])`,
			want:       wantValue("a-b-c-d"),
		},
		{
			name:       "math in comparison with logical operations",
			expression: `TestEval((a) => Len(a) + 1 > 3 and IsString(a), ["d"])`,
			want:       wantValue(false),
		},
		{
			name:         "duplicate formals are rejected",
			expression:   `TestEval((value, value) => value, ["hello lambda"])`,
			wantParseErr: `duplicate local identifier "value"`,
		},
		{
			name:       "no parameters",
			expression: `TestEval(() => "result", [])`,
			want:       wantValue("result"),
		},
		{
			name:         "too many formals (0 formals)",
			expression:   `TestEval((a, b) => a, [])`,
			wantParseErr: "lambda should be defined with exactly 0 formal(s), but has 2",
		},
		{
			name:         "too many formals (1 formal)",
			expression:   `TestEval((a, b) => a, [1])`,
			wantParseErr: "lambda should be defined with exactly 1 formal(s), but has 2",
		},
		{
			name:         "not enough formals (2 formals)",
			expression:   `TestEval((a) => a, [1, 2])`,
			wantParseErr: "lambda should be defined with exactly 2 formal(s), but has 1",
		},
		{
			name:         "too many formals in nested lambda",
			expression:   `TestEval((a) => TestEval((b, c, d) => a + b + c + d, [2, 3]), [1])`,
			wantParseErr: "lambda should be defined with exactly 2 formal(s), but has 3",
		},
		{
			name:         "lambdas can't return another lambda",
			expression:   `TestEval((a) => () => a, [])`,
			wantParseErr: "lambda body cannot result into another lambda expression",
		},
		{
			name:         "lambdas can't be used as indexing keys",
			expression:   `attributes[(v) => v]`,
			wantParseErr: "expression has invalid syntax",
		},
		{
			name:       "argument shadowed",
			expression: `TestEval((a, b) => a == 1 and TestEval((a) => a == 3, [3]), [1, 1])`,
			want:       wantValue(true),
		},
		{
			name:      "lambda in conditions",
			condition: `TestEval((a, b) => a == b, [1, 1]) == true`,
			want:      wantValue(true),
		},
		{
			name:      "lambda in editor parameter",
			statement: `set(resource.attributes["test"], TestEval((value) => ToUpperCase(value), ["pass"]))`,
			want: func(tCtx *ottllog.TransformContext) any {
				tCtx.GetResource().Attributes().PutStr("test", "PASS")
				return tCtx
			},
		},
		{
			name:      "lambda in statement where condition",
			statement: `set(resource.attributes["test"], "pass") where TestEval((value) => ToUpperCase(value), ["pass"]) == "PASS"`,
			want: func(tCtx *ottllog.TransformContext) any {
				tCtx.GetResource().Attributes().PutStr("test", "pass")
				return tCtx
			},
		},
		{
			name:       "lambda with left blank identifier",
			expression: `TestEval((_, value) => value, ["skip", "pass"])`,
			want:       wantValue("pass"),
		},
		{
			name:       "lambda with multiple blank identifiers",
			expression: `TestEval((_, _, value) => value, ["skip", "skip too", "pass"])`,
			want:       wantValue("pass"),
		},
		{
			name:       "lambda with all blank identifiers",
			expression: `TestEval((_,_,_) => "pass", ["skip", "ignore", "next"])`,
			want:       wantValue("pass"),
		},
		{
			name:       "lambda with right blank identifiers",
			expression: `TestEval((_,_,v) => v, ["skip", "ignore", "next"])`,
			want:       wantValue("next"),
		},
		{
			name:       "lambda with right blank identifiers",
			expression: `TestEval((_,_,attributes) => attributes, ["skip", "ignore", "next"])`,
			want:       wantValue("next"),
		},
		{
			name:         "lambda can't use blank identifiers in the body",
			expression:   `TestEval((_) => _, ["blank"])`,
			wantParseErr: "expression has invalid syntax",
		},
	}

	functions := ottlfuncs.StandardFuncs[*ottllog.TransformContext]()
	lambdaEvalFunc := newLambdaEvalFactory[*ottllog.TransformContext]()
	functions[lambdaEvalFunc.Name()] = lambdaEvalFunc

	parser, err := ottllog.NewParser(
		functions,
		componenttest.NewNopTelemetrySettings(),
	)

	require.NoError(t, err)

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if (tt.statement != "" && tt.expression != "") ||
				(tt.statement != "" && tt.condition != "") ||
				(tt.expression != "" && tt.condition != "") {
				t.Fatalf("cannot specify more than one of statement, expression, and condition")
			}

			tCtx := constructLogTransformContextValueExpressions()
			t.Cleanup(tCtx.Close)

			requireParse := func(err error) bool {
				t.Helper()
				if tt.wantParseErr != "" {
					require.ErrorContains(t, err, tt.wantParseErr)
					return false
				}
				require.NoError(t, err)
				return true
			}
			requireEval := func(err error) bool {
				t.Helper()
				if tt.wantErr != "" {
					require.ErrorContains(t, err, tt.wantErr)
					return false
				}
				require.NoError(t, err)
				return true
			}

			var result any
			switch {
			case tt.statement != "":
				st, err := parser.ParseStatement(tt.statement)
				if !requireParse(err) {
					return
				}
				evalCtx := constructLogTransformContextValueExpressions()
				_, _, err = st.Execute(t.Context(), evalCtx)
				if !requireEval(err) {
					return
				}
				result = evalCtx
			case tt.condition != "":
				cd, err := parser.ParseCondition(tt.condition)
				if !requireParse(err) {
					return
				}
				result, err = cd.Eval(t.Context(), tCtx)
				if !requireEval(err) {
					return
				}
			case tt.expression != "":
				ve, err := parser.ParseValueExpression(tt.expression)
				if !requireParse(err) {
					return
				}
				result, err = ve.Eval(t.Context(), tCtx)
				if !requireEval(err) {
					return
				}
			}

			assert.Equal(t, tt.want(tCtx), result)
		})
	}
}

func Test_ProcessTraces_TraceContext(t *testing.T) {
	tests := []struct {
		statement string
		want      func(*ottlspan.TransformContext)
	}{
		{
			statement: `set(attributes["entrypoint-root"], name) where IsRootSpan()`,
			want: func(tCtx *ottlspan.TransformContext) {
				tCtx.GetSpan().Attributes().PutStr("entrypoint-root", "operationB")
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.statement, func(t *testing.T) {
			settings := componenttest.NewNopTelemetrySettings()
			funcs := ottlfuncs.StandardFuncs[*ottlspan.TransformContext]()
			isRootSpanFactory := ottlfuncs.NewIsRootSpanFactory()
			funcs[isRootSpanFactory.Name()] = isRootSpanFactory
			spanParser, err := ottlspan.NewParser(funcs, settings)
			require.NoError(t, err)
			spanStatements, err := spanParser.ParseStatement(tt.statement)
			require.NoError(t, err)

			tCtx := constructSpanTransformContext()
			defer tCtx.Close()
			_, _, err = spanStatements.Execute(t.Context(), tCtx)
			require.NoError(t, err)

			exTCtx := constructSpanTransformContext()
			defer exTCtx.Close()
			tt.want(exTCtx)

			require.NoError(t, ptracetest.CompareResourceSpans(newResourceSpans(exTCtx), newResourceSpans(tCtx)))
		})
	}
}

func Test_ProcessSpanEvents(t *testing.T) {
	tests := []struct {
		statement string
		want      func(*ottlspanevent.TransformContext)
	}{
		{
			statement: `set(attributes["index"], event_index)`,
			want: func(tCtx *ottlspanevent.TransformContext) {
				tCtx.GetSpanEvent().Attributes().PutInt("index", 0)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.statement, func(t *testing.T) {
			settings := componenttest.NewNopTelemetrySettings()
			funcs := ottlfuncs.StandardFuncs[*ottlspanevent.TransformContext]()

			spanEventParser, err := ottlspanevent.NewParser(funcs, settings)
			require.NoError(t, err)
			spanStatements, err := spanEventParser.ParseStatement(tt.statement)
			require.NoError(t, err)

			tCtx := constructSpanEventTransformContext()
			_, _, err = spanStatements.Execute(t.Context(), tCtx)
			require.NoError(t, err)

			exTCtx := constructSpanEventTransformContext()
			tt.want(exTCtx)

			require.NoError(t, ptracetest.CompareSpanEvent(newSpanEvent(exTCtx), newSpanEvent(tCtx)))
			tCtx.Close()
			exTCtx.Close()
		})
	}
}

func Test_e2e_shared_cache(t *testing.T) {
	execute := func(tCtx *ottllog.TransformContext, statement string) {
		statements, err := parseStatementWithAndWithoutPathContext(statement)
		require.NoError(t, err)
		for _, s := range statements {
			_, _, err = s.Execute(t.Context(), tCtx)
			require.NoError(t, err)
		}
	}

	rLogs := plog.NewResourceLogs()
	sLogs := rLogs.ScopeLogs().AppendEmpty()
	first := sLogs.LogRecords().AppendEmpty()
	first.Attributes().PutStr("name", "first")
	second := sLogs.LogRecords().AppendEmpty()
	third := sLogs.LogRecords().AppendEmpty()

	cache := pcommon.NewMap()

	firstCtx := ottllog.NewTransformContext(rLogs, sLogs, first, ottllog.WithCache(&cache))
	execute(firstCtx, `set(cache["name"], attributes["name"])`)
	firstCtx.Close()

	secondCtx := ottllog.NewTransformContext(rLogs, sLogs, second, ottllog.WithCache(&cache))
	execute(secondCtx, `set(attributes["name"], cache["name"])`)
	secondCtx.Close()

	thirdCtx := ottllog.NewTransformContext(rLogs, sLogs, third)
	execute(thirdCtx, `set(attributes["name"], cache["name"]) where cache["name"] != nil`)
	thirdCtx.Close()

	assert.Equal(t, map[string]any{"name": "first"}, second.Attributes().AsRaw())
	assert.Empty(t, third.Attributes().AsRaw())
	assert.Equal(t, map[string]any{"name": "first"}, cache.AsRaw())
}

func parseStatementWithAndWithoutPathContext(statement string) ([]*ottl.Statement[*ottllog.TransformContext], error) {
	settings := componenttest.NewNopTelemetrySettings()
	functions := ottlfuncs.StandardFuncs[*ottllog.TransformContext]()
	functions["SliceGetter"] = newSliceGetterFactory[*ottllog.TransformContext]()
	functions["TypedSlice"] = newTypedSliceFactory[*ottllog.TransformContext]()
	parserWithoutPathCtx, err := ottllog.NewParser(functions, settings)
	if err != nil {
		return nil, err
	}

	withoutPathCtxResult, err := parserWithoutPathCtx.ParseStatement(statement)
	if err != nil {
		return nil, err
	}

	parserWithPathCtx, err := ottllog.NewParser(functions, settings, ottllog.EnablePathContextNames())
	if err != nil {
		return nil, err
	}

	pc, err := ottl.NewParserCollection(settings,
		ottl.WithParserCollectionContext[*ottllog.TransformContext, *ottl.Statement[*ottllog.TransformContext]](
			ottllog.ContextName,
			&parserWithPathCtx,
			ottl.WithStatementConverter(func(_ *ottl.ParserCollection[*ottl.Statement[*ottllog.TransformContext]], _ ottl.StatementsGetter, parsedStatements []*ottl.Statement[*ottllog.TransformContext]) (*ottl.Statement[*ottllog.TransformContext], error) {
				return parsedStatements[0], nil
			}),
		))
	if err != nil {
		return nil, err
	}

	withPathCtxResult, err := pc.ParseStatementsWithContext(ottllog.ContextName, ottl.NewStatementsGetter([]string{statement}), true)
	if err != nil {
		return nil, err
	}

	return []*ottl.Statement[*ottllog.TransformContext]{withoutPathCtxResult, withPathCtxResult}, nil
}

func constructLogTransformContext() *ottllog.TransformContext {
	rLogs := plog.NewResourceLogs()
	rLogs.Resource().Attributes().PutStr("host.name", "localhost")
	rLogs.Resource().Attributes().PutStr("A|B|C", "newValue")

	scope := rLogs.ScopeLogs().AppendEmpty().Scope()
	scope.SetName("scope")

	logRecord := rLogs.ScopeLogs().At(0).LogRecords().AppendEmpty()
	logRecord.Body().SetStr("operationA")
	logRecord.SetTimestamp(TestLogTimestamp)
	logRecord.SetObservedTimestamp(TestObservedTimestamp)
	logRecord.SetDroppedAttributesCount(1)
	logRecord.SetFlags(plog.DefaultLogRecordFlags.WithIsSampled(true))
	logRecord.SetSeverityNumber(1)
	logRecord.SetTraceID(traceID)
	logRecord.SetSpanID(spanID)
	logRecord.Attributes().PutStr("encoding", "base64")
	logRecord.Attributes().PutStr("http.method", "get")
	logRecord.Attributes().PutStr("split_delimiter", "|")
	logRecord.Attributes().PutStr("dynamicprefix", "operation")
	logRecord.Attributes().PutStr("dynamicsuffix", "tionA")
	logRecord.Attributes().PutStr("http.path", "/health")
	logRecord.Attributes().PutStr("http.url", "http://localhost/health")
	logRecord.Attributes().PutStr("flags", "A|B|C")
	logRecord.Attributes().PutStr("total.string", "123456789")
	logRecord.Attributes().PutStr("A|B|C", "something")
	logRecord.Attributes().PutStr("foo", "foo")
	logRecord.Attributes().PutStr("slice", "slice")
	logRecord.Attributes().PutStr("val", "val2")
	logRecord.Attributes().PutInt("int_value", 0)
	logRecord.Attributes().PutStr("int_value_str", "0")
	logRecord.Attributes().PutStr("nil_string", "nil")
	logRecord.Attributes().PutEmpty("empty_value")
	logRecord.Attributes().PutStr("server.ip", "192.168.0.1")
	arr := logRecord.Attributes().PutEmptySlice("array")
	arr0 := arr.AppendEmpty()
	arr0.SetStr("looong")
	m := logRecord.Attributes().PutEmptyMap("foo")
	m.PutStr("bar", "pass")
	m.PutStr("flags", "pass")
	s := m.PutEmptySlice("slice")
	v := s.AppendEmpty()
	v.SetStr("val")
	m2 := m.PutEmptyMap("nested")
	m2.PutStr("test", "pass")

	s2 := logRecord.Attributes().PutEmptySlice("things")
	thing1 := s2.AppendEmpty().SetEmptyMap()
	thing1.PutStr("name", "foo")
	thing1.PutInt("value", 2)

	thing2 := s2.AppendEmpty().SetEmptyMap()
	thing2.PutStr("name", "bar")
	thing2.PutInt("value", 5)

	s3 := logRecord.Attributes().PutEmptySlice("slices")
	s3.AppendEmpty().SetStr("slice1")
	s3.AppendEmpty().SetStr("slice2")
	s3m1 := s3.AppendEmpty().SetEmptyMap()
	s3m1.PutStr("name", "foo")

	s4 := logRecord.Attributes().PutEmptySlice("primitiveValuesSlice")
	s4.AppendEmpty().SetStr("value1")
	s4.AppendEmpty().SetInt(42)
	s4.AppendEmpty().SetBool(true)

	return ottllog.NewTransformContext(rLogs, rLogs.ScopeLogs().At(0), logRecord)
}

func constructLogTransformContextEditors() *ottllog.TransformContext {
	rLogs := plog.NewResourceLogs()
	rLogs.Resource().Attributes().PutStr("host.name", "localhost")

	scope := rLogs.ScopeLogs().AppendEmpty().Scope()
	scope.SetName("scope")

	logRecord := rLogs.ScopeLogs().At(0).LogRecords().AppendEmpty()
	logRecord.Body().SetStr("operationA")
	logRecord.SetTimestamp(TestLogTimestamp)
	logRecord.SetObservedTimestamp(TestObservedTimestamp)
	logRecord.SetDroppedAttributesCount(1)
	logRecord.SetFlags(plog.DefaultLogRecordFlags.WithIsSampled(true))
	logRecord.SetSeverityNumber(1)
	logRecord.SetTraceID(traceID)
	logRecord.SetSpanID(spanID)
	logRecord.Attributes().PutStr("http.method", "get")
	logRecord.Attributes().PutStr("http.path", "/health")
	logRecord.Attributes().PutStr("http.url", "http://localhost/health")
	logRecord.Attributes().PutStr("flags", "A|B|C")
	logRecord.Attributes().PutStr("total.string", "123456789")
	mm := logRecord.Attributes().PutEmptyMap("conflict")
	mm1 := mm.PutEmptyMap("conflict1")
	mm1.PutStr("conflict2", "pass")
	mmm := logRecord.Attributes().PutEmptyMap("conflict.conflict1")
	mmm.PutStr("conflict2", "nopass")
	m := logRecord.Attributes().PutEmptyMap("foo")
	m.PutStr("bar", "pass")
	m.PutStr("flags", "pass")
	s := m.PutEmptySlice("slice")
	v := s.AppendEmpty()
	v.SetStr("val")
	m2 := m.PutEmptyMap("nested")
	m2.PutStr("test", "pass")

	s2 := logRecord.Attributes().PutEmptySlice("things")
	thing1 := s2.AppendEmpty().SetEmptyMap()
	thing1.PutStr("name", "foo")
	thing1.PutInt("value", 2)

	thing2 := s2.AppendEmpty().SetEmptyMap()
	thing2.PutStr("name", "bar")
	thing2.PutInt("value", 5)

	s3 := logRecord.Attributes().PutEmptySlice("slice2")
	s3.AppendEmpty().SetStr("val")
	s3.AppendEmpty().SetStr("foo")
	s3.AppendEmpty().SetStr("bar")
	s3.AppendEmpty().SetStr("baz")

	return ottllog.NewTransformContext(rLogs, rLogs.ScopeLogs().At(0), logRecord)
}

func constructLogTransformContextValueExpressions() *ottllog.TransformContext {
	rLogs := plog.NewResourceLogs()
	rLogs.Resource().Attributes().PutStr("host.name", "localhost")
	rLogs.Resource().Attributes().PutStr("A|B|C", "newValue")

	scope := rLogs.ScopeLogs().AppendEmpty().Scope()
	scope.SetName("scope")

	logRecord := rLogs.ScopeLogs().At(0).LogRecords().AppendEmpty()
	logRecord.Body().SetStr("operationA")
	logRecord.SetTimestamp(TestLogTimestamp)
	logRecord.SetObservedTimestamp(TestObservedTimestamp)
	logRecord.SetDroppedAttributesCount(1)
	logRecord.SetFlags(plog.DefaultLogRecordFlags.WithIsSampled(true))
	logRecord.SetSeverityNumber(1)
	logRecord.SetTraceID(traceID)
	logRecord.SetSpanID(spanID)
	logRecord.Attributes().PutStr("http.method", "get")
	logRecord.Attributes().PutStr("http.path", "/health")
	logRecord.Attributes().PutStr("http.url", "http://localhost/health")
	logRecord.Attributes().PutStr("flags", "A|B|C")
	logRecord.Attributes().PutStr("total.string", "123456789")
	logRecord.Attributes().PutStr("A|B|C", "something")
	logRecord.Attributes().PutStr("foo", "foo")
	logRecord.Attributes().PutStr("slice", "slice")
	logRecord.Attributes().PutStr("val", "val2")
	logRecord.Attributes().PutInt("int_value", 0)
	arr := logRecord.Attributes().PutEmptySlice("array")
	arr0 := arr.AppendEmpty()
	arr0.SetStr("looong")
	m := logRecord.Attributes().PutEmptyMap("foo")
	m.PutStr("bar", "pass")

	m2 := logRecord.Attributes().PutEmptyMap("foo2")
	s := m2.PutEmptySlice("slice")
	v := s.AppendEmpty()
	v.SetStr("val")

	m3 := logRecord.Attributes().PutEmptyMap("foo3")
	m31 := m3.PutEmptyMap("nested")
	m31.PutStr("test", "pass")

	s2 := logRecord.Attributes().PutEmptySlice("things")
	thing1 := s2.AppendEmpty().SetEmptyMap()
	thing1.PutStr("name", "foo")

	thing2 := s2.AppendEmpty().SetEmptyMap()
	thing2.PutStr("name", "bar")

	return ottllog.NewTransformContext(rLogs, rLogs.ScopeLogs().At(0), logRecord)
}

func constructSpanTransformContext() *ottlspan.TransformContext {
	rs := ptrace.NewResourceSpans()

	ss := rs.ScopeSpans().AppendEmpty()
	ss.Scope().SetName("scope")

	span := ss.Spans().AppendEmpty()
	fillSpanOne(span)

	return ottlspan.NewTransformContext(rs, ss, span)
}

func constructSpanEventTransformContext() *ottlspanevent.TransformContext {
	rs := ptrace.NewResourceSpans()

	ss := rs.ScopeSpans().AppendEmpty()
	ss.Scope().SetName("scope")

	span := ss.Spans().AppendEmpty()
	fillSpanOne(span)

	ev1 := span.Events().AppendEmpty()
	ev1.SetName("event-1")

	return ottlspanevent.NewTransformContext(rs, ss, span, ev1, ottlspanevent.WithEventIndex(0))
}

func newResourceLogs(tCtx *ottllog.TransformContext) plog.ResourceLogs {
	rl := plog.NewResourceLogs()
	tCtx.GetResource().CopyTo(rl.Resource())
	sl := rl.ScopeLogs().AppendEmpty()
	tCtx.GetInstrumentationScope().CopyTo(sl.Scope())
	l := sl.LogRecords().AppendEmpty()
	tCtx.GetLogRecord().CopyTo(l)
	return rl
}

func newResourceSpans(tCtx *ottlspan.TransformContext) ptrace.ResourceSpans {
	rl := ptrace.NewResourceSpans()
	tCtx.GetResource().CopyTo(rl.Resource())
	sl := rl.ScopeSpans().AppendEmpty()
	tCtx.GetInstrumentationScope().CopyTo(sl.Scope())
	l := sl.Spans().AppendEmpty()
	tCtx.GetSpan().CopyTo(l)
	return rl
}

func newSpanEvent(tCtx *ottlspanevent.TransformContext) ptrace.SpanEvent {
	dst := ptrace.NewSpanEvent()
	tCtx.GetSpanEvent().CopyTo(dst)
	return dst
}

func fillSpanOne(span ptrace.Span) {
	span.SetName("operationB")
	span.SetSpanID(spanID)
	span.SetTraceID(traceID)
}

func Benchmark_XML_Functions(b *testing.B) {
	testXML := `<Data><From><Test>1</Test><Test>2</Test></From><To></To></Data>`
	tCtxWithTestBody := func() *ottllog.TransformContext {
		rLogs := plog.NewResourceLogs()
		logRecord := rLogs.ScopeLogs().AppendEmpty().LogRecords().AppendEmpty()
		logRecord.Body().SetStr(testXML)
		return ottllog.NewTransformContext(rLogs, rLogs.ScopeLogs().At(0), logRecord)
	}

	settings := componenttest.NewNopTelemetrySettings()
	logParser, err := ottllog.NewParser(ottlfuncs.StandardFuncs[*ottllog.TransformContext](), settings)
	require.NoError(b, err)

	// Use a round trip composition to ensure each iteration of the benchmark is the same.
	// GetXML(body, "/Data/From/Test") returns "<Test>1</Test><Test>2</Test>"
	// InsertXML(body, "/Data/To", GetXML(...)) adds the two Test elements to the To element
	// RemoveXML(InsertXML(...) "/Data/To/Test") removes the Test elements which were just added
	// set overwrites the body, but the result should be the same as the original body
	roundTrip := `set(body, RemoveXML(InsertXML(body, "/Data/To", GetXML(body, "/Data/From/Test")), "/Data/To/Test"))`
	logStatements, err := logParser.ParseStatement(roundTrip)
	require.NoError(b, err)

	actualCtx := tCtxWithTestBody()
	b.ReportAllocs()

	for b.Loop() {
		_, _, err = logStatements.Execute(b.Context(), actualCtx)
		if err != nil {
			b.Fatal(err)
		}
	}

	actualCtx.Close()

	// Ensure correctness
	exCtx := tCtxWithTestBody()
	require.NoError(b, plogtest.CompareResourceLogs(newResourceLogs(exCtx), newResourceLogs(actualCtx)))
	exCtx.Close()
}

type lambdaEvalArguments[K any] struct {
	Expr   *lambda.LambdaExpression[K]
	Params []ottl.Getter[K]
}

func newLambdaEvalFactory[K any]() ottl.Factory[K] {
	return ottl.NewFactory("TestEval", &lambdaEvalArguments[K]{}, createLambdaEvalFunction[K])
}

func createLambdaEvalFunction[K any](_ ottl.FunctionContext, oArgs ottl.Arguments) (ottl.ExprFunc[K], error) {
	args, ok := oArgs.(*lambdaEvalArguments[K])
	if !ok {
		return nil, errors.New("lambdaEvalArguments args must be of type *lambdaEvalArguments[K]")
	}

	if err := args.Expr.ValidateArity(len(args.Params)); err != nil {
		return nil, err
	}

	return func(ctx context.Context, tCtx K) (any, error) {
		lb, err := args.Expr.Activate(ctx)
		if err != nil {
			return nil, err
		}
		defer lb.Close()
		for i, param := range args.Params {
			val, err := param.Get(ctx, tCtx)
			if err != nil {
				return nil, err
			}
			err = lb.SetArg(i, val)
			if err != nil {
				return nil, err
			}
		}
		return lb.Eval(tCtx)
	}, nil
}

func Test_e2e_clear_bytes_value(t *testing.T) {
	statement := `clear(attributes["byte_val"])`
	settings := componenttest.NewNopTelemetrySettings()
	parser, err := ottllog.NewParser(ottlfuncs.StandardFuncs[*ottllog.TransformContext](), settings)
	require.NoError(t, err)

	parsedStatement, err := parser.ParseStatement(statement)
	require.NoError(t, err)

	tCtx := constructLogTransformContext()
	tCtx.GetLogRecord().Attributes().PutEmptyBytes("byte_val").FromRaw([]byte{1, 2, 3})

	_, _, err = parsedStatement.Execute(t.Context(), tCtx)
	require.NoError(t, err)

	val, ok := tCtx.GetLogRecord().Attributes().Get("byte_val")
	require.True(t, ok)
	assert.Equal(t, pcommon.ValueTypeBytes, val.Type())
	assert.Empty(t, val.Bytes().AsRaw(), "byte array should be cleared to empty")
}

type sliceGetterArguments[K any] struct {
	Values       slicegetter.SliceGetter[K, ottl.StringLikeGetter[K]]
	ScalarValues ottl.Optional[slicegetter.SliceGetter[K, string]]
}

func newSliceGetterFactory[K any]() ottl.Factory[K] {
	return ottl.NewFactory("SliceGetter", &sliceGetterArguments[K]{}, createSliceGetterFunction[K])
}

func createSliceGetterFunction[K any](_ ottl.FunctionContext, oArgs ottl.Arguments) (ottl.ExprFunc[K], error) {
	args, ok := oArgs.(*sliceGetterArguments[K])
	if !ok {
		return nil, errors.New("sliceGetterArguments args must be of type *sliceGetterArguments[K]")
	}
	return func(ctx context.Context, tCtx K) (any, error) {
		vals, err := args.Values.Get(ctx, tCtx)
		if err != nil {
			return nil, err
		}

		sl := pcommon.NewSlice()
		sl.EnsureCapacity(len(vals))
		for _, g := range vals {
			val, hasValue, err := g.Get(ctx, tCtx)
			if err != nil {
				return nil, err
			}
			sv := sl.AppendEmpty()
			if hasValue {
				err = sv.FromRaw(val)
				if err != nil {
					return nil, err
				}
			}
		}

		if !args.ScalarValues.IsEmpty() {
			s := args.ScalarValues.Get()
			scalars, err := s.Get(ctx, tCtx)
			if err != nil {
				return nil, err
			}
			for _, v := range scalars {
				err := sl.AppendEmpty().FromRaw(v)
				if err != nil {
					return nil, err
				}
			}
		}
		return sl, nil
	}, nil
}

type typedSliceArguments struct {
	Kind string
}

// newTypedSliceFactory creates a test-only function that returns a []bool, []int64 or []float64,
// which no standard function returns.
func newTypedSliceFactory[K any]() ottl.Factory[K] {
	return ottl.NewFactory("TypedSlice", &typedSliceArguments{}, createTypedSliceFunction[K])
}

func createTypedSliceFunction[K any](_ ottl.FunctionContext, oArgs ottl.Arguments) (ottl.ExprFunc[K], error) {
	args, ok := oArgs.(*typedSliceArguments)
	if !ok {
		return nil, errors.New("typedSliceArguments args must be of type *typedSliceArguments")
	}
	return func(context.Context, K) (any, error) {
		switch args.Kind {
		case "bool":
			return []bool{true, false}, nil
		case "int64":
			return []int64{1, 2}, nil
		case "float64":
			return []float64{1.5, 2.5}, nil
		}
		return nil, errors.New("unsupported kind: " + args.Kind)
	}, nil
}

func Test_e2e_dynamic_slice_arguments_feature_gate(t *testing.T) {
	t.Cleanup(testutil.SetFeatureGateForTest(t, metadata.PkgOttlFunctionsEnableDynamicSliceArgumentsFeatureGate, false))
	parser, err := ottllog.NewParser(ottlfuncs.StandardFuncs[*ottllog.TransformContext](), componenttest.NewNopTelemetrySettings())
	require.NoError(t, err)

	_, err = parser.ParseStatement(`set(attributes["test"], Concat(Split(attributes["flags"], "|"), ":"))`)
	require.ErrorContains(t, err, metadata.PkgOttlFunctionsEnableDynamicSliceArgumentsFeatureGate.ID())

	statement, err := parser.ParseStatement(`set(attributes["test"], Concat(["A", attributes["flags"]], ":"))`)
	require.NoError(t, err)
	tCtx := constructLogTransformContext()
	_, _, err = statement.Execute(t.Context(), tCtx)
	require.NoError(t, err)
	got, ok := tCtx.GetLogRecord().Attributes().Get("test")
	require.True(t, ok)
	assert.Equal(t, "A:A|B|C", got.Str())
}

func Test_e2e_slice_arguments_reject_non_slice_literals(t *testing.T) {
	t.Cleanup(testutil.SetFeatureGateForTest(t, metadata.PkgOttlFunctionsEnableDynamicSliceArgumentsFeatureGate, true))
	parser, err := ottllog.NewParser(ottlfuncs.StandardFuncs[*ottllog.TransformContext](), componenttest.NewNopTelemetrySettings())
	require.NoError(t, err)

	tests := []struct {
		statement string
		wantErr   string
	}{
		{
			statement: `keep_keys(attributes, "http.method")`,
			wantErr:   `call to "keep_keys": invalid argument at position 1: expected a slice, got string`,
		},
		{
			statement: `set(attributes["test"], Concat("a", "-"))`,
			wantErr:   `call to "Concat": invalid argument at position 0: expected a slice, got string`,
		},
		{
			statement: `set(attributes["test"], Concat(1, "-"))`,
			wantErr:   `call to "Concat": invalid argument at position 0: expected a slice, got int64`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.statement, func(t *testing.T) {
			_, err := parser.ParseStatement(tt.statement)
			require.ErrorContains(t, err, tt.wantErr)
		})
	}
}

func Test_e2e_dynamic_map_keys_feature_gate(t *testing.T) {
	parser, err := ottllog.NewParser(ottlfuncs.StandardFuncs[*ottllog.TransformContext](), componenttest.NewNopTelemetrySettings())
	require.NoError(t, err)

	t.Run("disabled", func(t *testing.T) {
		t.Cleanup(testutil.SetFeatureGateForTest(t, metadata.PkgOttlEnableDynamicMapKeysFeatureGate, false))
		for _, statement := range []string{
			`set(attributes["test"], {ToUpperCase("key"): "value"})`,
			`set(attributes["test"], {attributes["http.method"]: "value"})`,
		} {
			_, err := parser.ParseStatement(statement)
			require.ErrorContains(t, err, metadata.PkgOttlEnableDynamicMapKeysFeatureGate.ID())
		}
	})

	t.Run("string literal keys are always allowed", func(t *testing.T) {
		t.Cleanup(testutil.SetFeatureGateForTest(t, metadata.PkgOttlEnableDynamicMapKeysFeatureGate, false))
		_, err := parser.ParseStatement(`set(attributes["test"], {"key": "value"})`)
		require.NoError(t, err)
	})

	t.Run("enabled", func(t *testing.T) {
		t.Cleanup(testutil.SetFeatureGateForTest(t, metadata.PkgOttlEnableDynamicMapKeysFeatureGate, true))
		_, err := parser.ParseStatement(`set(attributes["test"], {ToUpperCase("key"): "value"})`)
		require.NoError(t, err)
	})
}

func Test_e2e_otelcol_resource_paths(t *testing.T) {
	t.Cleanup(testutil.SetFeatureGateForTest(t, metadata.PkgOttlOtelcolEnableResourcePathsFeatureGate, true))
	settings := componenttest.NewNopTelemetrySettings()
	res := pcommon.NewResource()
	res.Attributes().PutStr("service.name", "collector")
	res.Attributes().PutStr("k", "orig")
	settings.Resource = res
	settings.ResourceSchemaURL = "https://example.com/schema"
	parser, err := ottllog.NewParser(ottlfuncs.StandardFuncs[*ottllog.TransformContext](), settings)
	require.NoError(t, err)

	t.Run("read", func(t *testing.T) {
		statement, err := parser.ParseStatement(`set(log.attributes["x"], otelcol.telemetry.resource.attributes["service.name"])`)
		require.NoError(t, err)
		tCtx := constructLogTransformContext()
		_, _, err = statement.Execute(t.Context(), tCtx)
		require.NoError(t, err)
		got, ok := tCtx.GetLogRecord().Attributes().Get("x")
		require.True(t, ok)
		assert.Equal(t, "collector", got.Str())
	})

	t.Run("read schema_url", func(t *testing.T) {
		statement, err := parser.ParseStatement(`set(log.attributes["x"], otelcol.telemetry.resource.schema_url)`)
		require.NoError(t, err)
		tCtx := constructLogTransformContext()
		_, _, err = statement.Execute(t.Context(), tCtx)
		require.NoError(t, err)
		got, ok := tCtx.GetLogRecord().Attributes().Get("x")
		require.True(t, ok)
		assert.Equal(t, "https://example.com/schema", got.Str())
	})

	for _, statement := range []string{
		`delete_key(otelcol.telemetry.resource.attributes, "k")`,
		`set(otelcol.telemetry.resource.attributes["k"], "v")`,
		`set(otelcol.telemetry.resource.schema_url, "x")`,
	} {
		t.Run(statement, func(t *testing.T) {
			stmt, err := parser.ParseStatement(statement)
			require.NoError(t, err)
			tCtx := constructLogTransformContext()
			_, _, err = stmt.Execute(t.Context(), tCtx)
			require.Error(t, err)

			expr, err := parser.ParseValueExpression(`otelcol.telemetry.resource.attributes["k"]`)
			require.NoError(t, err)
			got, err := expr.Eval(t.Context(), tCtx)
			require.NoError(t, err)
			assert.Equal(t, "orig", got)
			assert.Equal(t, map[string]any{"service.name": "collector", "k": "orig"}, settings.Resource.Attributes().AsRaw())
			assert.Equal(t, "https://example.com/schema", settings.ResourceSchemaURL)
		})
	}
}

func Test_e2e_otelcol_resource_paths_feature_gate(t *testing.T) {
	t.Cleanup(testutil.SetFeatureGateForTest(t, metadata.PkgOttlOtelcolEnableResourcePathsFeatureGate, false))
	parser, err := ottllog.NewParser(ottlfuncs.StandardFuncs[*ottllog.TransformContext](), componenttest.NewNopTelemetrySettings())
	require.NoError(t, err)

	for _, statement := range []string{
		`set(log.attributes["x"], otelcol.telemetry.resource.attributes)`,
		`set(log.attributes["x"], otelcol.telemetry.resource.attributes["k"])`,
		`set(log.attributes["x"], otelcol.telemetry.resource.schema_url)`,
	} {
		_, err = parser.ParseStatement(statement)
		require.ErrorContains(t, err, metadata.PkgOttlOtelcolEnableResourcePathsFeatureGate.ID())
	}

	_, err = parser.ParseStatement(`set(log.attributes["x"], otelcol.client.addr)`)
	require.NoError(t, err)
}

func Test_e2e_otelcol_resource_paths_uninitialized_resource(t *testing.T) {
	t.Cleanup(testutil.SetFeatureGateForTest(t, metadata.PkgOttlOtelcolEnableResourcePathsFeatureGate, true))
	settings := componenttest.NewNopTelemetrySettings()
	settings.Resource = pcommon.Resource{}
	parser, err := ottllog.NewParser(ottlfuncs.StandardFuncs[*ottllog.TransformContext](), settings)
	require.NoError(t, err)

	for _, statement := range []string{
		`set(log.attributes["x"], otelcol.telemetry.resource.attributes)`,
		`set(log.attributes["x"], otelcol.telemetry.resource.attributes["k"])`,
		`set(log.attributes["x"], otelcol.telemetry.resource.schema_url)`,
	} {
		_, err = parser.ParseStatement(statement)
		require.ErrorContains(t, err, "initialized resource")
	}

	_, err = parser.ParseStatement(`set(log.attributes["x"], otelcol.client.addr)`)
	require.NoError(t, err)
}
