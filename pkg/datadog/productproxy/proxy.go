// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package productproxy // import "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/datadog/productproxy"

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/url"
	"strings"
	"time"

	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/config/confighttp"
	"go.opentelemetry.io/collector/config/configopaque"
	"go.opentelemetry.io/collector/extension"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/common/boundedio"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/datadog/sdk"
)

// Settings carries the extension-owned identity and transport for forwarding.
type Settings struct {
	APIKey   configopaque.String
	Site     string
	Hostname string
	// Client configures the outbound HTTP client (proxy, TLS, timeouts).
	Client    confighttp.ClientConfig
	Extension extension.Settings
	// MaxRequestBodySize bounds each buffered SDK payload. It should match the
	// SDK listener limit; zero or less uses defaultMaxRequestBodySize.
	MaxRequestBodySize int64
}

// defaultMaxRequestBodySize matches the extension's listener limit with products enabled.
const defaultMaxRequestBodySize = 32 << 20

// target is one Datadog intake destination and the Agent-equivalent request
// policy applied when forwarding to it.
type target struct {
	subdomain string
	path      string // destination path, optionally with a fixed query
	bearer    bool   // authenticate with "Authorization: Bearer <api key>"
	appKey    bool   // add DD-APPLICATION-KEY when configured
	origin    string // DD-EVP-ORIGIN
	ddtags    bool   // merge host and configured tags into the ddtags query
	requestID bool   // add a DD-REQUEST-ID header
	accept202 bool   // report 202 Accepted from the intake as 200 OK
}

// Request headers that SDKs must not choose or that only make sense on the
// SDK-to-Collector hop. Credentials are always injected by the Collector.
var removedHeaders = []string{
	"Authorization", "Cookie", "DD-API-KEY", "DD-APPLICATION-KEY",
	"X-Datadog-EVP-Subdomain", "X-Datadog-NeedsAppKey",
	"X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto",
}

var hopHeaders = []string{
	"Connection", "Keep-Alive", "Proxy-Authenticate", "Proxy-Authorization",
	"Proxy-Connection", "Te", "Trailer", "Transfer-Encoding", "Upgrade", "Content-Length",
}

type proxy struct {
	config   *Config
	settings Settings
	metadata string
	client   *http.Client
	// baseURL returns the scheme and host for an intake subdomain.
	baseURL func(subdomain string) string
}

func newProxy(c *Config, set Settings) *proxy {
	tags := append([]string{"host:" + set.Hostname}, c.Tags...)
	if c.DefaultEnv != "" {
		tags = append(tags, "default_env:"+c.DefaultEnv)
	}
	return &proxy{
		config:   c,
		settings: set,
		metadata: strings.Join(tags, ","),
		baseURL:  func(subdomain string) string { return "https://" + subdomain + "." + set.Site },
	}
}

// Start builds the outbound client once the Collector host is available.
func (p *proxy) Start(ctx context.Context, host component.Host) error {
	client, err := p.settings.Client.ToClient(ctx, host.GetExtensions(), p.settings.Extension.TelemetrySettings)
	if err != nil {
		return err
	}
	// A followed redirect would resend the Collector's API key, and a 307 or 308
	// the payload, to a destination that was never checked against the intakes.
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	p.client = client
	return nil
}

// Shutdown releases idle upstream connections.
func (p *proxy) Shutdown(context.Context) error {
	if p.client != nil {
		p.client.CloseIdleConnections()
	}
	return nil
}

// Routes returns the SDK listener routes for every enabled product. The first
// route owns the shared forwarder lifecycle.
func Routes(c *Config, set Settings) []sdk.Route {
	if !c.Enabled() {
		return nil
	}
	if set.MaxRequestBodySize <= 0 {
		set.MaxRequestBodySize = defaultMaxRequestBodySize
	}
	p := newProxy(c, set)
	timeout := c.RequestTimeout + time.Second
	var routes []sdk.Route
	exact := func(path string, t target, allowQuery bool) {
		routes = append(routes, sdk.Route{
			Path: path, Method: http.MethodPost, Timeout: timeout, AllowQuery: allowQuery,
			Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { p.forward(w, r, t) }),
		})
	}
	if c.ContinuousProfiling.Enabled {
		exact("/profiling/v1/input", target{subdomain: "intake.profile", path: "/api/v2/profile", accept202: true}, false)
	}
	if c.DataStreamsMonitoring.Enabled {
		exact("/v0.1/pipeline_stats", target{subdomain: "trace.agent", path: "/api/v0.1/pipeline_stats"}, false)
	}
	if c.DataJobsMonitoring.Enabled {
		exact("/openlineage/api/v1/lineage", target{subdomain: "data-obs-intake", path: "/api/v1/lineage?api-version=2", bearer: true}, false)
	}
	if c.LiveDebugging.Enabled {
		exact("/debugger/v1/input", target{subdomain: "http-intake.logs", path: "/api/v2/logs", origin: "agent-debugger", ddtags: true, requestID: true}, true)
		exact("/debugger/v1/diagnostics", target{subdomain: "debugger-intake", path: "/api/v2/debugger", origin: "agent-debugger", ddtags: true, requestID: true}, true)
		exact("/debugger/v2/input", target{subdomain: "debugger-intake", path: "/api/v2/debugger", origin: "agent-debugger", ddtags: true, requestID: true}, true)
		exact("/symdb/v1/input", target{subdomain: "debugger-intake", path: "/api/v2/debugger", origin: "agent-symdb", ddtags: true, requestID: true}, true)
	}
	if evp := evpTargets(c); len(evp) > 0 {
		for _, prefix := range []string{"/evp_proxy/v2/", "/evp_proxy/v4/"} {
			routes = append(routes, sdk.Route{
				Path: prefix, Method: http.MethodPost, Timeout: timeout, Prefix: true,
				Handler: p.evpHandler(prefix, evp),
			})
		}
	}
	routes[0].Component = p
	return routes
}

// evpTargets lists the EVP subdomain and path pairs SDKs may reach through
// /evp_proxy/. Anything else is rejected rather than forwarded.
func evpTargets(c *Config) map[string]target {
	targets := map[string]target{}
	add := func(subdomain, path string, appKey bool) {
		targets[subdomain+path] = target{subdomain: subdomain, path: path, appKey: appKey}
	}
	if c.LLMObservability.Enabled {
		add("llmobs-intake", "/api/v2/llmobs", false)
		add("api", "/api/intake/llm-obs/v1/eval-metric", true)
		add("api", "/api/intake/llm-obs/v2/eval-metric", true)
	}
	if c.CIVisibility.Enabled {
		add("citestcycle-intake", "/api/v2/citestcycle", false)
		add("citestcov-intake", "/api/v2/citestcov", false)
		add("ci-intake", "/api/v2/cicovreprt", false)
		for _, path := range []string{
			"/api/v2/libraries/tests/services/setting", "/api/v2/ci/tests/skippable",
			"/api/v2/ci/libraries/tests", "/api/v2/ci/libraries/tests/flaky",
			"/api/v2/test/libraries/test-management/tests",
			"/api/v2/git/repository/search_commits", "/api/v2/git/repository/packfile",
		} {
			add("api", path, false)
		}
	}
	return targets
}

func (p *proxy) evpHandler(prefix string, targets map[string]target) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		subdomain := r.Header.Get("X-Datadog-EVP-Subdomain")
		if subdomain == "" {
			http.Error(w, "X-Datadog-EVP-Subdomain is required", http.StatusBadRequest)
			return
		}
		t, ok := targets[subdomain+"/"+strings.TrimPrefix(r.URL.Path, prefix)]
		if !ok {
			http.Error(w, "EVP destination is not enabled", http.StatusForbidden)
			return
		}
		p.forward(w, r, t)
	})
}

func (p *proxy) forward(w http.ResponseWriter, r *http.Request, t target) {
	logger := p.settings.Extension.Logger
	if p.client == nil {
		http.Error(w, "product forwarding is not started", http.StatusServiceUnavailable)
		return
	}
	body, err := boundedio.ReadAll(r.Body, p.settings.MaxRequestBodySize)
	if err != nil {
		if maxErr := (*http.MaxBytesError)(nil); errors.As(err, &maxErr) || errors.Is(err, boundedio.ErrTooLarge) {
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "could not read request body", http.StatusBadRequest)
		return
	}
	destination, err := url.Parse(p.baseURL(t.subdomain) + t.path)
	if err != nil {
		http.Error(w, "invalid destination", http.StatusInternalServerError)
		return
	}
	if t.ddtags {
		query := r.URL.Query()
		maps.Copy(query, destination.Query())
		tags := query.Get("ddtags")
		if tags != "" {
			tags += ","
		}
		query.Set("ddtags", tags+p.metadata)
		destination.RawQuery = query.Encode()
	}
	ctx, cancel := context.WithTimeout(r.Context(), p.config.RequestTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, r.Method, destination.String(), bytes.NewReader(body))
	if err != nil {
		http.Error(w, "invalid request", http.StatusInternalServerError)
		return
	}
	request.Header = r.Header.Clone()
	for _, name := range append(hopHeaders, removedHeaders...) {
		request.Header.Del(name)
	}
	if t.bearer {
		request.Header.Set("Authorization", "Bearer "+string(p.settings.APIKey))
	} else {
		request.Header.Set("DD-API-KEY", string(p.settings.APIKey))
	}
	if t.appKey && p.config.ApplicationKey != "" {
		request.Header.Set("DD-APPLICATION-KEY", string(p.config.ApplicationKey))
	}
	request.Header.Set("X-Datadog-Hostname", p.settings.Hostname)
	request.Header.Set("X-Datadog-Additional-Tags", p.metadata)
	if p.config.DefaultEnv != "" {
		request.Header.Set("X-Datadog-AgentDefaultEnv", p.config.DefaultEnv)
	}
	if t.origin != "" {
		request.Header.Set("DD-EVP-ORIGIN", t.origin)
	}
	if t.requestID {
		request.Header.Set("DD-REQUEST-ID", requestID())
	}
	response, err := p.client.Do(request)
	if err != nil {
		status := http.StatusBadGateway
		if errors.Is(err, context.DeadlineExceeded) {
			status = http.StatusGatewayTimeout
		}
		logger.Warn("Datadog product forwarding failed", zap.String("path", r.URL.Path), zap.String("intake", t.subdomain), zap.Error(err))
		http.Error(w, http.StatusText(status), status)
		return
	}
	defer response.Body.Close()
	maps.Copy(w.Header(), response.Header)
	for _, name := range hopHeaders {
		w.Header().Del(name)
	}
	status := response.StatusCode
	if t.accept202 && status == http.StatusAccepted {
		status = http.StatusOK
	}
	logger.Debug("Forwarded Datadog product payload", zap.String("path", r.URL.Path), zap.String("intake", t.subdomain), zap.Int("status", response.StatusCode))
	w.WriteHeader(status)
	if _, err := io.Copy(w, response.Body); err != nil {
		logger.Debug("Could not relay the Datadog intake response", zap.String("path", r.URL.Path), zap.Error(err))
	}
}

func requestID() string {
	var id [16]byte
	_, _ = rand.Read(id[:])
	return hex.EncodeToString(id[:])
}
