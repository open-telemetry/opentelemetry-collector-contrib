// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package productproxy

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/config/confighttp"
	"go.opentelemetry.io/collector/extension"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/datadog/sdk"
)

type captured struct {
	path   string
	query  url.Values
	header http.Header
	body   string
}

type intake struct {
	mu       sync.Mutex
	requests []captured
	status   int
}

func (in *intake) last(t *testing.T) captured {
	t.Helper()
	in.mu.Lock()
	defer in.mu.Unlock()
	require.NotEmpty(t, in.requests)
	return in.requests[len(in.requests)-1]
}

// newTestProxy points every intake subdomain at one local server; the selected
// subdomain is the first segment of the recorded path.
func newTestProxy(t *testing.T, c *Config) (*proxy, []sdk.Route, *intake) {
	t.Helper()
	in := &intake{status: http.StatusAccepted}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		in.mu.Lock()
		in.requests = append(in.requests, captured{path: r.URL.Path, query: r.URL.Query(), header: r.Header.Clone(), body: string(body)})
		status := in.status
		in.mu.Unlock()
		w.Header().Set("X-Intake", "yes")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	t.Cleanup(server.Close)
	set := Settings{
		APIKey: "collector-key", Site: "datadoghq.com", Hostname: "collector-host", Client: confighttp.NewDefaultClientConfig(),
		Extension: extension.Settings{ID: component.MustNewID("datadog"), TelemetrySettings: componenttest.NewNopTelemetrySettings()},
	}
	routes := Routes(c, set)
	require.NotEmpty(t, routes)
	p := routes[0].Component.(*proxy)
	p.client = server.Client()
	// The selected intake subdomain becomes the first path segment.
	p.baseURL = func(subdomain string) string { return server.URL + "/" + subdomain }
	return p, routes, in
}

func serve(t *testing.T, routes []sdk.Route, path string, header http.Header, body string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	maps.Copy(request.Header, header)
	for _, route := range routes {
		if (route.Prefix && strings.HasPrefix(request.URL.Path, route.Path)) || request.URL.Path == route.Path {
			recorder := httptest.NewRecorder()
			route.Handler.ServeHTTP(recorder, request)
			return recorder
		}
	}
	t.Fatalf("no route for %s", path)
	return nil
}

func allProducts() *Config {
	c := DefaultConfig()
	c.DefaultEnv = "staging"
	c.Tags = []string{"team:apm"}
	c.ApplicationKey = "collector-app-key"
	for _, product := range []*ProductConfig{
		&c.ContinuousProfiling, &c.DataStreamsMonitoring, &c.DataJobsMonitoring,
		&c.LLMObservability, &c.CIVisibility, &c.LiveDebugging,
	} {
		product.Enabled = true
	}
	return c
}

func TestProfilingForwardingInjectsCredentialsAndMapsStatus(t *testing.T) {
	_, routes, in := newTestProxy(t, allProducts())
	header := http.Header{"Dd-Api-Key": {"sdk-key"}, "Authorization": {"secret"}, "Cookie": {"c"}, "Content-Type": {"multipart/form-data; boundary=x"}}
	response := serve(t, routes, "/profiling/v1/input", header, "profile-bytes")
	require.Equal(t, http.StatusOK, response.Code, "202 from the profile intake is reported as 200")
	require.Equal(t, "yes", response.Header().Get("X-Intake"))
	got := in.last(t)
	require.Equal(t, "/intake.profile/api/v2/profile", got.path)
	require.Equal(t, "profile-bytes", got.body)
	require.Equal(t, "collector-key", got.header.Get("DD-API-KEY"))
	require.Empty(t, got.header.Get("Authorization"))
	require.Empty(t, got.header.Get("Cookie"))
	require.Equal(t, "multipart/form-data; boundary=x", got.header.Get("Content-Type"))
	require.Equal(t, "collector-host", got.header.Get("X-Datadog-Hostname"))
	require.Equal(t, "staging", got.header.Get("X-Datadog-AgentDefaultEnv"))
	require.Equal(t, "host:collector-host,team:apm,default_env:staging", got.header.Get("X-Datadog-Additional-Tags"))
}

func TestDataJobsUsesBearerAndFixedQuery(t *testing.T) {
	_, routes, in := newTestProxy(t, allProducts())
	require.Equal(t, http.StatusAccepted, serve(t, routes, "/openlineage/api/v1/lineage", nil, "{}").Code)
	got := in.last(t)
	require.Equal(t, "/data-obs-intake/api/v1/lineage", got.path)
	require.Equal(t, "2", got.query.Get("api-version"))
	require.Equal(t, "Bearer collector-key", got.header.Get("Authorization"))
	require.Empty(t, got.header.Get("DD-API-KEY"))
}

func TestEVPAllowlist(t *testing.T) {
	_, routes, in := newTestProxy(t, allProducts())
	evp := func(subdomain string) http.Header {
		return http.Header{"X-Datadog-Evp-Subdomain": {subdomain}, "Dd-Application-Key": {"sdk-app-key"}, "X-Datadog-Needsappkey": {"true"}}
	}
	require.Equal(t, http.StatusAccepted, serve(t, routes, "/evp_proxy/v4/api/v2/llmobs", evp("llmobs-intake"), "span").Code)
	got := in.last(t)
	require.Equal(t, "/llmobs-intake/api/v2/llmobs", got.path)
	require.Empty(t, got.header.Get("DD-APPLICATION-KEY"), "SDK application keys are never forwarded")
	require.Empty(t, got.header.Get("X-Datadog-EVP-Subdomain"))

	require.Equal(t, http.StatusAccepted, serve(t, routes, "/evp_proxy/v2/api/intake/llm-obs/v2/eval-metric", evp("api"), "m").Code)
	require.Equal(t, "collector-app-key", in.last(t).header.Get("DD-APPLICATION-KEY"))

	require.Equal(t, http.StatusAccepted, serve(t, routes, "/evp_proxy/v2/api/v2/citestcycle", evp("citestcycle-intake"), "ci").Code)

	require.Equal(t, http.StatusForbidden, serve(t, routes, "/evp_proxy/v2/api/v2/llmobs", evp("attacker.example"), "x").Code)
	require.Equal(t, http.StatusForbidden, serve(t, routes, "/evp_proxy/v2/api/v1/validate", evp("api"), "x").Code)
	require.Equal(t, http.StatusBadRequest, serve(t, routes, "/evp_proxy/v2/api/v2/llmobs", nil, "x").Code)
}

func TestDebuggerMergesTagsAndMarksOrigin(t *testing.T) {
	_, routes, in := newTestProxy(t, allProducts())
	require.Equal(t, http.StatusAccepted, serve(t, routes, "/debugger/v1/input?ddtags=service:web", nil, "[]").Code)
	got := in.last(t)
	require.Equal(t, "/http-intake.logs/api/v2/logs", got.path)
	require.Equal(t, "service:web,host:collector-host,team:apm,default_env:staging", got.query.Get("ddtags"))
	require.Equal(t, "agent-debugger", got.header.Get("DD-EVP-ORIGIN"))
	require.Len(t, got.header.Get("DD-REQUEST-ID"), 32)

	require.Equal(t, http.StatusAccepted, serve(t, routes, "/symdb/v1/input", nil, "symbols").Code)
	got = in.last(t)
	require.Equal(t, "/debugger-intake/api/v2/debugger", got.path)
	require.Equal(t, "agent-symdb", got.header.Get("DD-EVP-ORIGIN"))
	require.Equal(t, "host:collector-host,team:apm,default_env:staging", got.query.Get("ddtags"))
}

func TestUpstreamFailures(t *testing.T) {
	p, routes, in := newTestProxy(t, allProducts())
	in.status = http.StatusForbidden
	require.Equal(t, http.StatusForbidden, serve(t, routes, "/v0.1/pipeline_stats", nil, "x").Code, "intake errors pass through")
	p.baseURL = func(string) string { return "http://127.0.0.1:1" }
	require.Equal(t, http.StatusBadGateway, serve(t, routes, "/v0.1/pipeline_stats", nil, "x").Code)
	p.client = nil
	require.Equal(t, http.StatusServiceUnavailable, serve(t, routes, "/v0.1/pipeline_stats", nil, "x").Code)
}

func TestRedirectsAreNotFollowed(t *testing.T) {
	var followed atomic.Bool
	elsewhere := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { followed.Store(true) }))
	t.Cleanup(elsewhere.Close)
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, elsewhere.URL, http.StatusTemporaryRedirect)
	}))
	t.Cleanup(redirect.Close)
	p, routes, _ := newTestProxy(t, allProducts())
	require.NoError(t, p.Start(t.Context(), componenttest.NewNopHost()))
	p.baseURL = func(string) string { return redirect.URL }
	response := serve(t, routes, "/v0.1/pipeline_stats", nil, "payload")
	require.Equal(t, http.StatusTemporaryRedirect, response.Code, "the redirect is relayed, not followed")
	require.False(t, followed.Load(), "the Collector API key and payload must not follow a redirect")
	require.NoError(t, p.Shutdown(t.Context()))
}

func TestRoutesAndValidation(t *testing.T) {
	require.Nil(t, Routes(DefaultConfig(), Settings{}))
	c := DefaultConfig()
	c.LiveDebugging.Enabled = true
	paths := []string{}
	for _, route := range Routes(c, Settings{}) {
		paths = append(paths, route.Path)
	}
	require.Equal(t, []string{"/debugger/v1/input", "/debugger/v1/diagnostics", "/debugger/v2/input", "/symdb/v1/input"}, paths)

	require.NoError(t, ValidateConfig(DefaultConfig(), ""), "disabled products need no site")
	require.NoError(t, ValidateConfig(c, "us5.datadoghq.com"))
	for _, site := range []string{"", "https://datadoghq.com", "datadoghq.com/x", ".datadoghq.com", "a b"} {
		require.Error(t, ValidateConfig(c, site), site)
	}
	c.Tags = []string{"a,b"}
	require.ErrorContains(t, ValidateConfig(c, "datadoghq.com"), "tags")
	c.Tags = nil
	c.RequestTimeout = 0
	require.ErrorContains(t, ValidateConfig(c, "datadoghq.com"), "request_timeout")
}

// TestThroughSDKListener checks discovery, lifecycle and decompressed bodies
// on the real shared SDK listener.
func TestThroughSDKListener(t *testing.T) {
	in := &intake{status: http.StatusAccepted}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		in.mu.Lock()
		in.requests = append(in.requests, captured{path: r.URL.Path, header: r.Header.Clone(), body: string(body)})
		in.mu.Unlock()
		w.WriteHeader(http.StatusAccepted)
	}))
	t.Cleanup(upstream.Close)
	set := Settings{
		APIKey: "collector-key", Site: "datadoghq.com", Hostname: "h", Client: confighttp.NewDefaultClientConfig(),
		Extension: extension.Settings{ID: component.MustNewID("datadog"), TelemetrySettings: componenttest.NewNopTelemetrySettings()},
	}
	routes := Routes(allProducts(), set)
	routes[0].Component.(*proxy).baseURL = func(subdomain string) string { return upstream.URL + "/" + subdomain }
	config := sdk.DefaultConfig()
	config.ServerConfig.NetAddr.Endpoint = freeAddress(t)
	config.API.Key = set.APIKey // the listener also forwards instrumentation telemetry
	listener, err := sdk.New(set.Extension, config, routes...)
	require.NoError(t, err)
	require.NoError(t, listener.Start(t.Context(), componenttest.NewNopHost()))
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 5*time.Second)
		defer cancel()
		require.NoError(t, listener.Shutdown(ctx))
	})
	address := "http://" + config.ServerConfig.NetAddr.Endpoint

	response, err := http.Get(address + "/info")
	require.NoError(t, err)
	var info struct {
		Endpoints []string `json:"endpoints"`
	}
	require.NoError(t, json.NewDecoder(response.Body).Decode(&info))
	require.NoError(t, response.Body.Close())
	for _, endpoint := range []string{"/profiling/v1/input", "/evp_proxy/v2/", "/evp_proxy/v4/", "/debugger/v1/input", "/telemetry/proxy/"} {
		require.Contains(t, info.Endpoints, endpoint)
	}

	var compressed bytes.Buffer
	writer := gzip.NewWriter(&compressed)
	_, _ = writer.Write([]byte(`[{"message":"probe emitting"}]`))
	require.NoError(t, writer.Close())
	request, err := http.NewRequest(http.MethodPost, address+"/debugger/v2/input", &compressed)
	require.NoError(t, err)
	request.Header.Set("Content-Encoding", "gzip")
	response, err = http.DefaultClient.Do(request)
	require.NoError(t, err)
	require.NoError(t, response.Body.Close())
	require.Equal(t, http.StatusAccepted, response.StatusCode)
	got := in.last(t)
	require.Equal(t, `[{"message":"probe emitting"}]`, got.body)
	require.Empty(t, got.header.Get("Content-Encoding"), "the listener decompresses; the forwarded body is plain")
}

func freeAddress(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	address := listener.Addr().String()
	require.NoError(t, listener.Close())
	return address
}
