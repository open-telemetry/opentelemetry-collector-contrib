// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package sdk

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/extension"
)

var Type = component.MustNewType("datadog")

func startSDKServer(t *testing.T, server *sdkServer) string {
	t.Helper()
	require.NoError(t, server.Start(t.Context(), componenttest.NewNopHost()))
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 5*time.Second)
		defer cancel()
		require.NoError(t, server.Shutdown(ctx))
	})
	return "http://" + server.listener.Addr().String()
}

type routeComponent struct {
	started, stopped bool
	startErr         error
}

func (c *routeComponent) Start(context.Context, component.Host) error {
	c.started = true
	return c.startErr
}
func (c *routeComponent) Shutdown(context.Context) error { c.stopped = true; return nil }

func routeConfig() *Config {
	c := DefaultConfig()
	c.ServerConfig.NetAddr.Endpoint = "127.0.0.1:0"
	c.Version = "7.85.0"
	c.API.Key = "collector-secret"
	return c
}

func TestAdditionalRouteDiscoveryAndDecoding(t *testing.T) {
	config := routeConfig()
	lifecycle := &routeComponent{}
	payload := []byte(`{"client":"sdk"}`)
	route := Route{Path: "/v0.7/config", Method: http.MethodPost, Timeout: time.Second, Component: lifecycle, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil || !bytes.Equal(payload, body) {
			t.Error("route did not receive decoded request")
		}
		w.WriteHeader(http.StatusOK)
	})}
	ext, err := New(extension.Settings{ID: component.NewID(Type), TelemetrySettings: componenttest.NewNopTelemetrySettings()}, config, route)
	require.NoError(t, err)
	s := ext.(*sdkServer)
	address := startSDKServer(t, s)
	require.True(t, lifecycle.started)
	response, err := http.Get(address + "/info")
	require.NoError(t, err)
	var info struct {
		Version   string
		Endpoints []string
	}
	require.NoError(t, json.NewDecoder(response.Body).Decode(&info))
	require.NoError(t, response.Body.Close())
	require.Contains(t, info.Endpoints, "/v0.7/config")
	require.Equal(t, []string{"/v0.7/config", telemetryDiscoveryPath}, info.Endpoints)
	require.Equal(t, config.Version, info.Version)
	var compressed bytes.Buffer
	writer := gzip.NewWriter(&compressed)
	_, err = writer.Write(payload)
	require.NoError(t, err)
	require.NoError(t, writer.Close())
	req, err := http.NewRequest(http.MethodPost, address+route.Path, &compressed)
	require.NoError(t, err)
	req.Header.Set("Content-Encoding", "gzip")
	response, err = http.DefaultClient.Do(req)
	require.NoError(t, err)
	require.NoError(t, response.Body.Close())
	require.Equal(t, http.StatusOK, response.StatusCode)
	require.NoError(t, s.Shutdown(t.Context()))
	require.True(t, lifecycle.stopped)
}

func TestAdditionalRouteTimeout(t *testing.T) {
	release, finished := make(chan struct{}), make(chan struct{})
	route := Route{Path: "/v0.7/config", Method: http.MethodPost, Timeout: 30 * time.Millisecond, Handler: http.HandlerFunc(func(http.ResponseWriter, *http.Request) { defer close(finished); <-release })}
	ext, err := New(extension.Settings{ID: component.NewID(Type), TelemetrySettings: componenttest.NewNopTelemetrySettings()}, routeConfig(), route)
	require.NoError(t, err)
	address := startSDKServer(t, ext.(*sdkServer))
	defer func() { close(release); <-finished }()
	client := &http.Client{Timeout: time.Second}
	response, err := client.Post(address+route.Path, "application/json", strings.NewReader(`{}`))
	require.NoError(t, err)
	require.NoError(t, response.Body.Close())
	require.Equal(t, http.StatusServiceUnavailable, response.StatusCode)
}

func TestAdditionalRouteStartFailureReleasesResources(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	address := listener.Addr().String()
	require.NoError(t, listener.Close())
	config := routeConfig()
	config.ServerConfig.NetAddr.Endpoint = address
	first, failed := &routeComponent{}, &routeComponent{startErr: errors.New("route unavailable")}
	handler := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
	ext, err := New(extension.Settings{ID: component.NewID(Type), TelemetrySettings: componenttest.NewNopTelemetrySettings()}, config,
		Route{Path: "/first", Method: http.MethodPost, Timeout: time.Second, Handler: handler, Component: first},
		Route{Path: "/second", Method: http.MethodPost, Timeout: time.Second, Handler: handler, Component: failed})
	require.NoError(t, err)
	require.ErrorContains(t, ext.Start(t.Context(), componenttest.NewNopHost()), "route unavailable")
	require.True(t, first.started)
	require.True(t, first.stopped)
	listener, err = net.Listen("tcp", address)
	require.NoError(t, err)
	require.NoError(t, listener.Close())
}

func TestReservedSDKRoutesAreRejected(t *testing.T) {
	for _, path := range []string{"/info", telemetryPath, "/path?query=x", "not-a-path"} {
		route := Route{Path: path, Method: http.MethodPost, Timeout: time.Second, Handler: http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})}
		_, err := New(extension.Settings{}, routeConfig(), route)
		require.Error(t, err)
	}
}

func TestListenerHTTPContract(t *testing.T) {
	route := Route{Path: "/v0.7/config", Method: http.MethodPost, Timeout: time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})}
	server, err := New(extension.Settings{TelemetrySettings: componenttest.NewNopTelemetrySettings()}, routeConfig(), route)
	require.NoError(t, err)
	address := startSDKServer(t, server.(*sdkServer))
	for _, tc := range []struct {
		method, path string
		status       int
	}{
		{http.MethodGet, "/info", http.StatusOK},
		{http.MethodPost, "/info", http.StatusMethodNotAllowed},
		{http.MethodGet, "/info?key=value", http.StatusBadRequest},
		{http.MethodPost, "/v0.7/config", http.StatusNoContent},
		{http.MethodGet, "/v0.7/config", http.StatusMethodNotAllowed},
		{http.MethodGet, telemetryPath, http.StatusMethodNotAllowed},
		{http.MethodPost, "/v0.4/traces", http.StatusNotFound},
	} {
		t.Run(tc.method+tc.path, func(t *testing.T) {
			request, requestErr := http.NewRequest(tc.method, address+tc.path, http.NoBody)
			require.NoError(t, requestErr)
			response, requestErr := http.DefaultClient.Do(request)
			require.NoError(t, requestErr)
			require.NoError(t, response.Body.Close())
			require.Equal(t, tc.status, response.StatusCode)
			require.Equal(t, "no-store", response.Header.Get("Cache-Control"))
		})
	}
}

func TestListenerValidation(t *testing.T) {
	_, err := New(extension.Settings{}, routeConfig())
	require.ErrorContains(t, err, "at least one SDK capability")
	config := routeConfig()
	config.ServerConfig.MaxRequestBodySize = 0
	require.ErrorContains(t, ValidateConfig(config), "max_request_body_size")
	config = routeConfig()
	config.ServerConfig.NetAddr.Endpoint = "invalid"
	require.ErrorContains(t, ValidateConfig(config), "sdk_endpoint")
}

func TestTelemetryUsesListenerBodyLimit(t *testing.T) {
	config := routeConfig()
	config.ServerConfig.MaxRequestBodySize = 2
	route := Route{Path: "/v0.7/config", Method: http.MethodPost, Timeout: time.Second, Handler: http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})}
	server, err := New(extension.Settings{TelemetrySettings: componenttest.NewNopTelemetrySettings()}, config, route)
	require.NoError(t, err)
	sdk := server.(*sdkServer)
	sdk.routes[len(sdk.routes)-1].Component.(*instrumentationTelemetry).endpoint = "http://127.0.0.1:0"
	address := startSDKServer(t, sdk)
	request, err := http.NewRequest(http.MethodPost, address+telemetryPath, strings.NewReader(`{"oversized":true}`))
	require.NoError(t, err)
	request.ContentLength = -1
	response, err := http.DefaultClient.Do(request)
	require.NoError(t, err)
	require.NoError(t, response.Body.Close())
	require.Equal(t, http.StatusRequestEntityTooLarge, response.StatusCode)
}

func TestPrefixAndQueryRoutes(t *testing.T) {
	named := func(name string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, name+" "+r.URL.RequestURI())
		})
	}
	routes := []Route{
		{Path: "/evp_proxy/v2/", Method: http.MethodPost, Timeout: time.Second, Prefix: true, Handler: named("evp")},
		{Path: "/evp_proxy/v2/api/", Method: http.MethodPost, Timeout: time.Second, Prefix: true, Handler: named("evp-api")},
		{Path: "/debugger/v1/input", Method: http.MethodPost, Timeout: time.Second, AllowQuery: true, Handler: named("debugger")},
		{Path: "/v0.7/config", Method: http.MethodPost, Timeout: time.Second, Handler: named("rc")},
	}
	server, err := New(extension.Settings{TelemetrySettings: componenttest.NewNopTelemetrySettings()}, routeConfig(), routes...)
	require.NoError(t, err)
	address := startSDKServer(t, server.(*sdkServer))
	for _, tc := range []struct {
		path   string
		status int
		body   string
	}{
		{"/evp_proxy/v2/x/y", http.StatusOK, "evp /evp_proxy/v2/x/y"},
		{"/evp_proxy/v2/api/v2/llmobs", http.StatusOK, "evp-api /evp_proxy/v2/api/v2/llmobs"},
		{"/evp_proxy/v2/", http.StatusNotFound, ""},
		{"/evp_proxy/v2/x?q=1", http.StatusBadRequest, ""},
		{"/debugger/v1/input?ddtags=a:b", http.StatusOK, "debugger /debugger/v1/input?ddtags=a:b"},
		{"/v0.7/config?q=1", http.StatusBadRequest, ""},
	} {
		t.Run(tc.path, func(t *testing.T) {
			response, requestErr := http.Post(address+tc.path, "application/json", http.NoBody)
			require.NoError(t, requestErr)
			body, readErr := io.ReadAll(response.Body)
			require.NoError(t, readErr)
			require.NoError(t, response.Body.Close())
			require.Equal(t, tc.status, response.StatusCode)
			if tc.body != "" {
				require.Equal(t, tc.body, string(body))
			}
		})
	}
	response, err := http.Get(address + "/info")
	require.NoError(t, err)
	var info struct {
		Endpoints []string `json:"endpoints"`
	}
	require.NoError(t, json.NewDecoder(response.Body).Decode(&info))
	require.NoError(t, response.Body.Close())
	require.ElementsMatch(t, []string{"/evp_proxy/v2/", "/evp_proxy/v2/api/", "/debugger/v1/input", "/v0.7/config", telemetryDiscoveryPath}, info.Endpoints)
}

func TestPrefixRouteValidation(t *testing.T) {
	route := Route{Path: "/evp_proxy/v2", Method: http.MethodPost, Timeout: time.Second, Prefix: true, Handler: http.NotFoundHandler()}
	_, err := New(extension.Settings{}, routeConfig(), route)
	require.ErrorContains(t, err, "must end with /")
}
