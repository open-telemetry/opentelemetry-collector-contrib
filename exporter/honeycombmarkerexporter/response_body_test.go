// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package honeycombmarkerexporter

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
)

func TestDefaultResponseBodyLimit(t *testing.T) {
	cfg := NewFactory().CreateDefaultConfig().(*Config)
	require.True(t, cfg.ClientConfig.ResponseBody.HasValue())
	assert.Equal(t, int64(defaultMaxResponseBodySize), cfg.ClientConfig.ResponseBody.Get().MaxSize)
	assert.Equal(t, "truncate", cfg.ClientConfig.ResponseBody.Get().MaxSizeHandler)
}

func TestDefaultResponseBodyLimitApplied(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(bytes.Repeat([]byte("a"), 2*defaultMaxResponseBodySize))
	}))
	defer srv.Close()

	cfg := NewFactory().CreateDefaultConfig().(*Config)
	client, err := cfg.ClientConfig.ToClient(t.Context(), nil, componenttest.NewNopTelemetrySettings())
	require.NoError(t, err)

	resp, err := client.Get(srv.URL) //nolint:noctx // test-only request to a local server
	require.NoError(t, err)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.Len(t, body, defaultMaxResponseBodySize)
}
