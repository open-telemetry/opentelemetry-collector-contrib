// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package xk8stest

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1client "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/client-go/rest"
)

func TestFetchContainerLogs(t *testing.T) {
	tests := []struct {
		name    string
		handler http.HandlerFunc
		maxSize int64
		want    string
	}{
		{
			name:    "under limit",
			handler: writeLogs("a\nb\n"),
			maxSize: 1024,
			want:    "a\nb",
		},
		{
			name:    "exactly at limit",
			handler: writeLogs("abcd"),
			maxSize: 4,
			want:    "abcd",
		},
		{
			name:    "over limit keeps the start",
			handler: writeLogs("0123456789"),
			maxSize: 4,
			want:    "0123",
		},
		{
			name: "stream cut short",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Length", "100")
				_, _ = io.WriteString(w, "0123456789")
			},
			maxSize: 1024,
			want:    "",
		},
		{
			name: "server error",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				http.Error(w, "boom", http.StatusInternalServerError)
			},
			maxSize: 1024,
			want:    "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mux := http.NewServeMux()
			mux.HandleFunc("GET /api/v1/namespaces/default/pods/collector/log", tt.handler)
			srv := httptest.NewServer(mux)
			defer srv.Close()

			client, err := corev1client.NewForConfig(&rest.Config{Host: srv.URL})
			require.NoError(t, err)

			got := fetchContainerLogs(t.Context(), client, "default", "collector", "otelcol", false, nil, tt.maxSize)
			assert.Equal(t, tt.want, got)
		})
	}
}

func writeLogs(logs string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, logs)
	}
}
