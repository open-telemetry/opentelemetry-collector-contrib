// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package dockerobserver

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/extension/extensiontest"

	"github.com/open-telemetry/opentelemetry-collector-contrib/extension/observer/dockerobserver/internal/metadata"
)

// TestLifecycle stands in for the mdatagen lifecycle test, which needs a live Docker
// daemon. Talking to a mock daemon lets it run on every supported platform in CI.
func TestLifecycle(t *testing.T) {
	containerID := "babc5a6d7af2a48e7f52e1da26047024dcf98b737e754c9c3459bb84d1e4f80c"
	containerJSON, err := os.ReadFile(filepath.Join("testdata", "container.json"))
	require.NoError(t, err)

	mockDockerEngine := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/v" + defaultDockerAPIVersion + "/containers/json":
			rw.Header().Set("Content-Type", "application/json")
			rw.WriteHeader(http.StatusOK)
			_, _ = rw.Write([]byte(`[{"Id":"` + containerID + `","Image":"nginx:1.17","State":"running"}]`))
		case "/v" + defaultDockerAPIVersion + "/containers/" + containerID + "/json":
			rw.Header().Set("Content-Type", "application/json")
			rw.WriteHeader(http.StatusOK)
			_, _ = rw.Write(containerJSON)
		case "/v" + defaultDockerAPIVersion + "/events":
			rw.Header().Set("Content-Type", "application/json")
			rw.WriteHeader(http.StatusOK)
			if flusher, ok := rw.(http.Flusher); ok {
				flusher.Flush()
			}
			<-req.Context().Done()
		default:
			rw.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mockDockerEngine.Close()

	factory := NewFactory()
	cfg := factory.CreateDefaultConfig().(*Config)
	cfg.Config.Endpoint = mockDockerEngine.URL

	for range 2 {
		ext, err := factory.Create(t.Context(), extensiontest.NewNopSettings(metadata.Type), cfg)
		require.NoError(t, err)
		require.NoError(t, ext.Start(t.Context(), componenttest.NewNopHost()))
		require.NoError(t, ext.Shutdown(t.Context()))
	}
}
