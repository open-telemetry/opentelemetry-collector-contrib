// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package nsxtreceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/nsxtreceiver"

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/config/confighttp"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/common/boundedio"
)

const (
	goodUser     = ""
	goodPassword = ""
	user500      = "user500"
	badPassword  = "password123"
)

func TestNewClientFailureToParse(t *testing.T) {
	clientConfig := confighttp.NewDefaultClientConfig()
	clientConfig.Endpoint = "http://\x00"
	_, err := newClient(t.Context(), &Config{
		ClientConfig: clientConfig,
	}, componenttest.NewNopTelemetrySettings(), componenttest.NewNopHost(), zap.NewNop())
	require.Error(t, err)
}

func TestTransportNodes(t *testing.T) {
	nsxMock := mockServer(t)
	defer nsxMock.Close()

	clientConfig := confighttp.NewDefaultClientConfig()
	clientConfig.Endpoint = nsxMock.URL
	client, err := newClient(t.Context(), &Config{
		ClientConfig: clientConfig,
	}, componenttest.NewNopTelemetrySettings(), componenttest.NewNopHost(), zap.NewNop())
	require.NoError(t, err)
	nodes, err := client.TransportNodes(t.Context())
	require.NoError(t, err)
	require.NotEmpty(t, nodes)
}

func TestClusterNodes(t *testing.T) {
	nsxMock := mockServer(t)
	defer nsxMock.Close()

	clientConfig := confighttp.NewDefaultClientConfig()
	clientConfig.Endpoint = nsxMock.URL
	client, err := newClient(t.Context(), &Config{
		ClientConfig: clientConfig,
	}, componenttest.NewNopTelemetrySettings(), componenttest.NewNopHost(), zap.NewNop())
	require.NoError(t, err)
	nodes, err := client.ClusterNodes(t.Context())
	require.NoError(t, err)
	require.NotEmpty(t, nodes)
}

func TestClusterNodeInterface(t *testing.T) {
	nsxMock := mockServer(t)
	defer nsxMock.Close()

	clientConfig := confighttp.NewDefaultClientConfig()
	clientConfig.Endpoint = nsxMock.URL
	client, err := newClient(t.Context(), &Config{
		ClientConfig: clientConfig,
	}, componenttest.NewNopTelemetrySettings(), componenttest.NewNopHost(), zap.NewNop())
	require.NoError(t, err)
	iFaces, err := client.Interfaces(t.Context(), managerNode1, managerClass)
	require.NoError(t, err)
	require.NotEmpty(t, iFaces)
}

func TestTransportNodeInterface(t *testing.T) {
	nsxMock := mockServer(t)
	defer nsxMock.Close()

	clientConfig := confighttp.NewDefaultClientConfig()
	clientConfig.Endpoint = nsxMock.URL
	client, err := newClient(t.Context(), &Config{
		ClientConfig: clientConfig,
	}, componenttest.NewNopTelemetrySettings(), componenttest.NewNopHost(), zap.NewNop())
	require.NoError(t, err)
	iFaces, err := client.Interfaces(t.Context(), transportNode1, transportClass)
	require.NoError(t, err)
	require.NotEmpty(t, iFaces)
}

func TestTransportNodeStatus(t *testing.T) {
	nsxMock := mockServer(t)
	defer nsxMock.Close()

	clientConfig := confighttp.NewDefaultClientConfig()
	clientConfig.Endpoint = nsxMock.URL
	client, err := newClient(t.Context(), &Config{
		ClientConfig: clientConfig,
	}, componenttest.NewNopTelemetrySettings(), componenttest.NewNopHost(), zap.NewNop())
	require.NoError(t, err)
	transportStatus, err := client.NodeStatus(t.Context(), transportNode1, transportClass)
	require.NoError(t, err)
	require.NotZero(t, transportStatus.SystemStatus.MemTotal)
}

func TestClusterNodeStatus(t *testing.T) {
	nsxMock := mockServer(t)
	defer nsxMock.Close()

	clientConfig := confighttp.NewDefaultClientConfig()
	clientConfig.Endpoint = nsxMock.URL
	client, err := newClient(t.Context(), &Config{
		ClientConfig: clientConfig,
	}, componenttest.NewNopTelemetrySettings(), componenttest.NewNopHost(), zap.NewNop())
	require.NoError(t, err)
	transportStatus, err := client.NodeStatus(t.Context(), managerNode1, managerClass)
	require.NoError(t, err)
	require.NotZero(t, transportStatus.SystemStatus.MemTotal)
}

func TestTransportNodeInterfaceStatus(t *testing.T) {
	nsxMock := mockServer(t)
	defer nsxMock.Close()

	clientConfig := confighttp.NewDefaultClientConfig()
	clientConfig.Endpoint = nsxMock.URL
	client, err := newClient(t.Context(), &Config{
		ClientConfig: clientConfig,
	}, componenttest.NewNopTelemetrySettings(), componenttest.NewNopHost(), zap.NewNop())
	require.NoError(t, err)
	iStats, err := client.InterfaceStatus(t.Context(), transportNode1, transportNodeNic1, transportClass)
	require.NoError(t, err)
	require.NotZero(t, iStats.RxBytes)
}

func TestManagerNodeInterfaceStatus(t *testing.T) {
	nsxMock := mockServer(t)
	defer nsxMock.Close()

	clientConfig := confighttp.NewDefaultClientConfig()
	clientConfig.Endpoint = nsxMock.URL
	client, err := newClient(t.Context(), &Config{
		ClientConfig: clientConfig,
	}, componenttest.NewNopTelemetrySettings(), componenttest.NewNopHost(), zap.NewNop())
	require.NoError(t, err)
	iStats, err := client.InterfaceStatus(t.Context(), managerNode1, managerNodeNic1, managerClass)
	require.NoError(t, err)
	require.NotZero(t, iStats.RxBytes)
}

func TestDoRequestBadUrl(t *testing.T) {
	nsxMock := mockServer(t)
	defer nsxMock.Close()

	clientConfig := confighttp.NewDefaultClientConfig()
	clientConfig.Endpoint = nsxMock.URL
	client, err := newClient(t.Context(), &Config{
		ClientConfig: clientConfig,
	}, componenttest.NewNopTelemetrySettings(), componenttest.NewNopHost(), zap.NewNop())
	require.NoError(t, err)

	_, err = client.doRequest(t.Context(), "\x00")
	require.ErrorContains(t, err, "parse")
}

func TestPermissionDenied_ClusterNodes(t *testing.T) {
	nsxMock := mockServer(t)
	defer nsxMock.Close()

	clientConfig := confighttp.NewDefaultClientConfig()
	clientConfig.Endpoint = nsxMock.URL
	client, err := newClient(t.Context(), &Config{
		Password:     badPassword,
		ClientConfig: clientConfig,
	}, componenttest.NewNopTelemetrySettings(), componenttest.NewNopHost(), zap.NewNop())
	require.NoError(t, err)

	_, err = client.ClusterNodes(t.Context())
	require.ErrorContains(t, err, errUnauthorized.Error())
}

func TestPermissionDenied_Interfaces(t *testing.T) {
	nsxMock := mockServer(t)
	defer nsxMock.Close()

	clientConfig := confighttp.NewDefaultClientConfig()
	clientConfig.Endpoint = nsxMock.URL
	client, err := newClient(t.Context(), &Config{
		Password:     badPassword,
		ClientConfig: clientConfig,
	}, componenttest.NewNopTelemetrySettings(), componenttest.NewNopHost(), zap.NewNop())
	require.NoError(t, err)

	_, err = client.Interfaces(t.Context(), managerNode1, managerClass)
	require.ErrorContains(t, err, errUnauthorized.Error())
}

func TestPermissionDenied_InterfaceStatus(t *testing.T) {
	nsxMock := mockServer(t)
	defer nsxMock.Close()

	clientConfig := confighttp.NewDefaultClientConfig()
	clientConfig.Endpoint = nsxMock.URL
	client, err := newClient(t.Context(), &Config{
		Password:     badPassword,
		ClientConfig: clientConfig,
	}, componenttest.NewNopTelemetrySettings(), componenttest.NewNopHost(), zap.NewNop())
	require.NoError(t, err)

	_, err = client.InterfaceStatus(t.Context(), managerNode1, managerNodeNic1, managerClass)
	require.ErrorContains(t, err, errUnauthorized.Error())
}

func TestPermissionDenied_NodeStatus(t *testing.T) {
	nsxMock := mockServer(t)
	defer nsxMock.Close()

	clientConfig := confighttp.NewDefaultClientConfig()
	clientConfig.Endpoint = nsxMock.URL
	client, err := newClient(t.Context(), &Config{
		Password:     badPassword,
		ClientConfig: clientConfig,
	}, componenttest.NewNopTelemetrySettings(), componenttest.NewNopHost(), zap.NewNop())
	require.NoError(t, err)

	_, err = client.NodeStatus(t.Context(), managerNode1, managerClass)
	require.ErrorContains(t, err, errUnauthorized.Error())
}

func TestPermissionDenied_TransportNodes(t *testing.T) {
	nsxMock := mockServer(t)
	defer nsxMock.Close()

	clientConfig := confighttp.NewDefaultClientConfig()
	clientConfig.Endpoint = nsxMock.URL
	client, err := newClient(t.Context(), &Config{
		Password:     badPassword,
		ClientConfig: clientConfig,
	}, componenttest.NewNopTelemetrySettings(), componenttest.NewNopHost(), zap.NewNop())
	require.NoError(t, err)

	_, err = client.TransportNodes(t.Context())
	require.ErrorContains(t, err, errUnauthorized.Error())
}

func TestInternalServerError(t *testing.T) {
	nsxMock := mockServer(t)
	defer nsxMock.Close()

	clientConfig := confighttp.NewDefaultClientConfig()
	clientConfig.Endpoint = nsxMock.URL
	client, err := newClient(t.Context(), &Config{
		Username:     user500,
		ClientConfig: clientConfig,
	}, componenttest.NewNopTelemetrySettings(), componenttest.NewNopHost(), zap.NewNop())
	require.NoError(t, err)

	_, err = client.ClusterNodes(t.Context())
	require.ErrorContains(t, err, "500")
}

// mockServer gives a mock NSX REST API server for testing; if username or password is included, they will be required for the client.
// otherwise, authorization is ignored.
func mockServer(t *testing.T) *httptest.Server {
	tNodeBytes, err := os.ReadFile(filepath.Join("testdata", "metrics", "transport_nodes.json"))
	require.NoError(t, err)

	cNodeBytes, err := os.ReadFile(filepath.Join("testdata", "metrics", "cluster_nodes.json"))
	require.NoError(t, err)

	mNodeInterfaces, err := os.ReadFile(filepath.Join("testdata", "metrics", "nodes", "cluster", managerNode1, "interfaces", "index.json"))
	require.NoError(t, err)

	tNodeInterfaces, err := os.ReadFile(filepath.Join("testdata", "metrics", "nodes", "transport", transportNode1, "interfaces", "index.json"))
	require.NoError(t, err)

	tNodeStatus, err := os.ReadFile(filepath.Join("testdata", "metrics", "nodes", "transport", transportNode1, "status.json"))
	require.NoError(t, err)

	mNodeStatus, err := os.ReadFile(filepath.Join("testdata", "metrics", "nodes", "cluster", managerNode1, "status.json"))
	require.NoError(t, err)

	tNodeInterfaceStats, err := os.ReadFile(filepath.Join("testdata", "metrics", "nodes", "transport", transportNode1, "interfaces", transportNodeNic1, "stats.json"))
	require.NoError(t, err)

	mNodeInterfaceStats, err := os.ReadFile(filepath.Join("testdata", "metrics", "nodes", "cluster", managerNode1, "interfaces", managerNodeNic1, "stats.json"))
	require.NoError(t, err)

	nsxMock := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		authUser, authPass, ok := req.BasicAuth()
		switch {
		case !ok:
			rw.WriteHeader(http.StatusUnauthorized)
			return
		case authUser == user500:
			rw.WriteHeader(http.StatusInternalServerError)
			return
		case authUser != goodUser || authPass != goodPassword:
			rw.WriteHeader(http.StatusForbidden)
			return
		}

		if req.URL.Path == "/api/v1/transport-nodes" {
			rw.WriteHeader(http.StatusOK)
			_, err = rw.Write(tNodeBytes)
			assert.NoError(t, err)
			return
		}

		if req.URL.Path == "/api/v1/cluster/nodes" {
			rw.WriteHeader(http.StatusOK)
			_, err = rw.Write(cNodeBytes)
			assert.NoError(t, err)
			return
		}

		if req.URL.Path == fmt.Sprintf("/api/v1/cluster/nodes/%s/network/interfaces", managerNode1) {
			rw.WriteHeader(http.StatusOK)
			_, err = rw.Write(mNodeInterfaces)
			assert.NoError(t, err)
			return
		}

		if req.URL.Path == fmt.Sprintf("/api/v1/transport-nodes/%s/status", transportNode1) {
			rw.WriteHeader(http.StatusOK)
			_, err = rw.Write(tNodeStatus)
			assert.NoError(t, err)
			return
		}

		if req.URL.Path == fmt.Sprintf("/api/v1/transport-nodes/%s/network/interfaces", transportNode1) {
			rw.WriteHeader(http.StatusOK)
			_, err = rw.Write(tNodeInterfaces)
			assert.NoError(t, err)
			return
		}

		if req.URL.Path == fmt.Sprintf("/api/v1/transport-nodes/%s/network/interfaces/%s/stats", transportNode1, transportNodeNic1) {
			rw.WriteHeader(http.StatusOK)
			_, err = rw.Write(tNodeInterfaceStats)
			assert.NoError(t, err)
			return
		}

		if req.URL.Path == fmt.Sprintf("/api/v1/cluster/nodes/%s/network/interfaces/%s/stats", managerNode1, managerNodeNic1) {
			rw.WriteHeader(http.StatusOK)
			_, err = rw.Write(mNodeInterfaceStats)
			assert.NoError(t, err)
			return
		}

		if req.URL.Path == fmt.Sprintf("/api/v1/cluster/nodes/%s/status", managerNode1) {
			rw.WriteHeader(http.StatusOK)
			_, err = rw.Write(mNodeStatus)
			assert.NoError(t, err)
			return
		}

		rw.WriteHeader(http.StatusNotFound)
	}))

	return nsxMock
}

func TestDoRequestResponseSizeLimits(t *testing.T) {
	tests := []struct {
		name   string
		status int
		size   int
	}{
		{name: "reply at limit", status: http.StatusOK, size: maxResponseSize},
		{name: "reply over limit", status: http.StatusOK, size: maxResponseSize + 1},
		{name: "error reply over limit", status: http.StatusInternalServerError, size: 2 * maxErrorBodySize},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tt.status)
				_, _ = w.Write(bytes.Repeat([]byte("a"), tt.size))
			}))
			defer ts.Close()

			clientConfig := confighttp.NewDefaultClientConfig()
			clientConfig.Endpoint = ts.URL
			client, err := newClient(t.Context(), &Config{
				ClientConfig: clientConfig,
			}, componenttest.NewNopTelemetrySettings(), componenttest.NewNopHost(), zap.NewNop())
			require.NoError(t, err)

			body, err := client.doRequest(t.Context(), "/api/v1/transport-nodes")
			switch {
			case tt.status != http.StatusOK:
				require.Error(t, err)
				assert.Less(t, len(err.Error()), maxErrorBodySize+100)
			case tt.size > maxResponseSize:
				require.ErrorIs(t, err, boundedio.ErrTooLarge)
			default:
				require.NoError(t, err)
				assert.Len(t, body, tt.size)
			}
		})
	}
}
