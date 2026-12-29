// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package alibabacloudlogserviceexporter

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"os"
	"sort"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

type logKeyValuePair struct {
	Key   string
	Value string
}

type logKeyValuePairs []logKeyValuePair

func (kv logKeyValuePairs) Len() int           { return len(kv) }
func (kv logKeyValuePairs) Swap(i, j int)      { kv[i], kv[j] = kv[j], kv[i] }
func (kv logKeyValuePairs) Less(i, j int) bool { return kv[i].Key < kv[j].Key }

func TestTraceDataToLogService(t *testing.T) {
	gotLogs := traceDataToLogServiceData(constructSpanData(), zap.NewNop())
	assert.Len(t, gotLogs, 2)

	gotLogPairs := make([][]logKeyValuePair, 0, len(gotLogs))

	for _, log := range gotLogs {
		pairs := make([]logKeyValuePair, 0, len(log.Contents))
		for _, content := range log.Contents {
			pairs = append(pairs, logKeyValuePair{
				Key:   content.GetKey(),
				Value: content.GetValue(),
			})
		}
		gotLogPairs = append(gotLogPairs, pairs)
	}

	wantLogs := make([][]logKeyValuePair, 0, len(gotLogs))
	resultLogFile := "./testdata/logservice_trace_data.json"
	if err := loadFromJSON(resultLogFile, &wantLogs); err != nil {
		t.Errorf("Failed load log key value pairs from %q: %v", resultLogFile, err)
		return
	}
	for j := range gotLogs {
		sort.Sort(logKeyValuePairs(gotLogPairs[j]))
		sort.Sort(logKeyValuePairs(wantLogs[j]))
		assert.Equal(t, wantLogs[j], gotLogPairs[j])
	}
}

func loadFromJSON(file string, obj any) error {
	blob, err := os.ReadFile(file)
	if err == nil {
		err = json.Unmarshal(blob, obj)
	}

	return err
}

func constructSpanData() ptrace.Traces {
	traces := ptrace.NewTraces()
	traces.ResourceSpans().EnsureCapacity(1)
	rspans := traces.ResourceSpans().AppendEmpty()
	fillResource(rspans.Resource())
	rspans.ScopeSpans().EnsureCapacity(1)
	ispans := rspans.ScopeSpans().AppendEmpty()
	ispans.Scope().SetName("golang-sls-exporter")
	ispans.Scope().SetVersion("v0.1.0")
	ispans.Spans().EnsureCapacity(2)
	fillHTTPClientSpan(ispans.Spans().AppendEmpty())
	fillHTTPServerSpan(ispans.Spans().AppendEmpty())
	return traces
}

func fillResource(resource pcommon.Resource) {
	attrs := resource.Attributes()
	attrs.PutStr("service.name", "signup_aggregator")
	attrs.PutStr("host.name", "xxx.et15")
	attrs.PutStr("container.name", "signup_aggregator")
	attrs.PutStr("container.image.name", "otel/signupaggregator")
	attrs.PutStr("container.image.tag", "v1")
	attrs.PutStr("cloud.provider", "aws")
	attrs.PutStr("cloud.account.id", "999999998")
	attrs.PutStr("cloud.region", "us-west-2")
	attrs.PutStr("cloud.availability_zone", "us-west-1b")
}

func fillHTTPClientSpan(span ptrace.Span) {
	attributes := make(map[string]any)
	attributes["http.method"] = http.MethodGet
	attributes["http.url"] = "https://api.example.com/users/junit"
	attributes["http.status_code"] = 200
	endTime := time.Unix(12300, 123456789)
	startTime := endTime.Add(-90 * time.Second)
	constructSpanAttributes(attributes).CopyTo(span.Attributes())

	span.SetTraceID(newTraceID())
	span.SetSpanID(newSegmentID())
	span.SetParentSpanID(newSegmentID())
	span.SetName("/users/junit")
	span.SetKind(ptrace.SpanKindClient)
	span.SetStartTimestamp(pcommon.NewTimestampFromTime(startTime))
	span.SetEndTimestamp(pcommon.NewTimestampFromTime(endTime))
	span.TraceState().FromRaw("x:y")

	event := span.Events().AppendEmpty()
	event.SetName("event")
	event.SetTimestamp(1024)
	event.Attributes().PutStr("key", "value")

	link := span.Links().AppendEmpty()
	link.TraceState().FromRaw("link:state")
	link.Attributes().PutStr("link", "true")

	status := span.Status()
	status.SetCode(1)
	status.SetMessage("OK")
}

func fillHTTPServerSpan(span ptrace.Span) {
	attributes := make(map[string]any)
	attributes["http.method"] = http.MethodGet
	attributes["http.url"] = "https://api.example.com/users/junit"
	attributes["http.client_ip"] = "192.168.15.32"
	attributes["http.status_code"] = 200
	endTime := time.Unix(12300, 123456789)
	startTime := endTime.Add(-90 * time.Second)
	constructSpanAttributes(attributes).CopyTo(span.Attributes())

	span.SetTraceID(newTraceID())
	span.SetSpanID(newSegmentID())
	span.SetParentSpanID(newSegmentID())
	span.SetName("/users/junit")
	span.SetKind(ptrace.SpanKindServer)
	span.SetStartTimestamp(pcommon.NewTimestampFromTime(startTime))
	span.SetEndTimestamp(pcommon.NewTimestampFromTime(endTime))

	status := span.Status()
	status.SetCode(2)
	status.SetMessage("something error")
}

func constructSpanAttributes(attributes map[string]any) pcommon.Map {
	attrs := pcommon.NewMap()
	for key, value := range attributes {
		switch cast := value.(type) {
		case int:
			attrs.PutInt(key, int64(cast))
		case int64:
			attrs.PutInt(key, cast)
		default:
			attrs.PutStr(key, fmt.Sprintf("%v", value))
		}
	}
	return attrs
}

func newTraceID() pcommon.TraceID {
	r := [16]byte{0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x52, 0x96, 0x9A, 0x89, 0x55, 0x57, 0x1A, 0x3F}
	return pcommon.TraceID(r)
}

func newSegmentID() pcommon.SpanID {
	r := [8]byte{0x00, 0x00, 0x00, 0x00, 0x00, 0x64, 0x7D, 0x98}
	return pcommon.SpanID(r)
}

func TestSpanKindToShortString(t *testing.T) {
	assert.Equal(t, "consumer", spanKindToShortString(ptrace.SpanKindConsumer))
	assert.Equal(t, "producer", spanKindToShortString(ptrace.SpanKindProducer))
	assert.Equal(t, "client", spanKindToShortString(ptrace.SpanKindClient))
	assert.Equal(t, "server", spanKindToShortString(ptrace.SpanKindServer))
	assert.Equal(t, "internal", spanKindToShortString(ptrace.SpanKindInternal))
	assert.Empty(t, spanKindToShortString(ptrace.SpanKindUnspecified))
}

func TestStatusCodeToShortString(t *testing.T) {
	assert.Equal(t, "OK", statusCodeToShortString(ptrace.StatusCodeOk))
	assert.Equal(t, "ERROR", statusCodeToShortString(ptrace.StatusCodeError))
	assert.Equal(t, "UNSET", statusCodeToShortString(ptrace.StatusCodeUnset))
}

func TestTraceDataToLogServiceWarnsOnMarshalErrors(t *testing.T) {
	core, warnings := observer.New(zap.WarnLevel)
	traces := ptrace.NewTraces()
	span := traces.ResourceSpans().AppendEmpty().ScopeSpans().AppendEmpty().Spans().AppendEmpty()
	span.SetTraceID(pcommon.TraceID{1})
	span.SetSpanID(pcommon.SpanID{2})
	span.Attributes().PutDouble("bad", math.NaN())
	span.Events().AppendEmpty().Attributes().PutDouble("bad", math.NaN())
	span.Links().AppendEmpty().Attributes().PutDouble("bad", math.NaN())

	logs := traceDataToLogServiceData(traces, zap.New(core))
	require.Len(t, logs, 1)
	contents := make(map[string]string)
	for _, content := range logs[0].Contents {
		contents[content.GetKey()] = content.GetValue()
	}
	require.Contains(t, contents, attributeField)
	assert.Empty(t, contents[attributeField])
	assert.Equal(t, "[]", contents[logsField])
	assert.Equal(t, "[]", contents[linksField])

	entries := warnings.FilterMessage("Failed to marshal span field").All()
	require.Len(t, entries, 3)
	var fields []any
	for _, warning := range entries {
		context := warning.ContextMap()
		fields = append(fields, context["field"])
		assert.Equal(t, contents[traceIDField], context["trace_id"])
		assert.Equal(t, contents[spanIDField], context["span_id"])
		assert.Contains(t, context["error"], "unsupported value: NaN")
	}
	assert.ElementsMatch(t, []any{attributeField, logsField, linksField}, fields)
}
