// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package azure // import "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/translator/azure"

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

func TestUnmarshalTracesInvalidURL(t *testing.T) {
	input := `{"records": [
		{
			"time": "2024-01-01T00:00:00Z",
			"OperationId": "0123456789abcdef0123456789abcdef",
			"Id": "0123456789abcdef",
			"ParentId": "0123456789abcdef",
			"Name": "invalid-url",
			"ResultCode": "400",
			"Url": "http://user:secret@example.com/%zz"
		},
		{
			"time": "2024-01-01T00:00:00Z",
			"OperationId": "0123456789abcdef0123456789abcdef",
			"Id": "0123456789abcdef",
			"ParentId": "0123456789abcdef",
			"Name": "valid-url",
			"ResultCode": "200",
			"Url": "https://example.com/path"
		}
	]}`

	core, logs := observer.New(zap.WarnLevel)
	traces, err := TracesUnmarshaler{Logger: zap.New(core)}.UnmarshalTraces([]byte(input))
	require.NoError(t, err)
	require.Equal(t, 2, traces.SpanCount())
	spans := traces.ResourceSpans().At(0).ScopeSpans().At(0).Spans()

	invalid := spans.At(0)
	assert.Equal(t, "invalid-url", invalid.Name())
	attrs := invalid.Attributes().AsRaw()
	assert.Equal(t, "http://user:secret@example.com/%zz", attrs["http.url"])
	assert.Equal(t, "400", attrs["http.response.status_code"])
	assert.NotContains(t, attrs, "http.host")
	assert.NotContains(t, attrs, "http.path")
	assert.NotContains(t, attrs, "http.scheme")

	// The URL can contain credentials, so it must not be logged.
	urlLogs := logs.FilterMessage("Invalid URL").All()
	require.Len(t, urlLogs, 1)
	assert.Equal(t, map[string]any{"spanID": "0123456789abcdef"}, urlLogs[0].ContextMap())

	valid := spans.At(1)
	assert.Equal(t, "valid-url", valid.Name())
	attrs = valid.Attributes().AsRaw()
	assert.Equal(t, "https://example.com/path", attrs["http.url"])
	assert.Equal(t, "example.com", attrs["http.host"])
	assert.Equal(t, "/path", attrs["http.path"])
	assert.Equal(t, "https", attrs["http.scheme"])
}
