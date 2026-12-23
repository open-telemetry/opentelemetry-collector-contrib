// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package sdk // import "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/datadog/sdk"

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"
	"time"

	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/config/confighttp"
	"go.opentelemetry.io/collector/config/configopaque"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/common/boundedio"
)

const (
	telemetryPath                  = "/telemetry/proxy/api/v2/apmtelemetry"
	telemetryDiscoveryPath         = "/telemetry/proxy/"
	telemetryMaxConcurrentRequests = 20
	telemetryTimeout               = 10 * time.Second
)

type instrumentationTelemetry struct {
	endpoint           string
	key                configopaque.String
	backend            confighttp.ClientConfig
	client             *http.Client
	lifetime           context.Context
	maxRequestBodySize int64
	slots              chan struct{}
}

func newTelemetryRoute(c *Config) Route {
	t := &instrumentationTelemetry{
		endpoint: "https://instrumentation-telemetry-intake." + c.API.Site + "/api/v2/apmtelemetry",
		key:      c.API.Key, backend: c.Backend, slots: make(chan struct{}, telemetryMaxConcurrentRequests),
		maxRequestBodySize: c.ServerConfig.MaxRequestBodySize,
	}
	return Route{Path: telemetryPath, Method: http.MethodPost, Timeout: telemetryTimeout + time.Second, Handler: http.HandlerFunc(t.serveHTTP), Component: t}
}

func (t *instrumentationTelemetry) Start(ctx context.Context, host component.Host) error {
	settings := component.TelemetrySettings{Logger: zap.NewNop()}
	// Do not instrument the forwarding client into the telemetry it forwards.
	client, err := t.backend.ToClient(ctx, host.GetExtensions(), settings)
	if err != nil {
		return err
	}
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	t.client, t.lifetime = client, ctx
	return nil
}

func (t *instrumentationTelemetry) Shutdown(context.Context) error {
	if t.client != nil {
		t.client.CloseIdleConnections()
	}
	return nil
}

func (t *instrumentationTelemetry) serveHTTP(w http.ResponseWriter, r *http.Request) {
	select {
	case t.slots <- struct{}{}:
		defer func() { <-t.slots }()
	default:
		telemetryUnavailable(w)
		return
	}
	// The shared listener limits both received and decompressed request bodies.
	body, err := boundedio.ReadAll(r.Body, t.maxRequestBodySize)
	if err != nil {
		http.Error(w, "invalid or oversized telemetry body", http.StatusRequestEntityTooLarge)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), telemetryTimeout)
	defer cancel()
	stop := context.AfterFunc(t.lifetime, cancel)
	defer stop()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.endpoint, bytes.NewReader(body))
	if err != nil {
		http.Error(w, "telemetry destination unavailable", http.StatusBadGateway)
		return
	}
	for key, values := range r.Header {
		name := strings.ToLower(key)
		allowed := name == "content-type" || name == "content-encoding" || strings.HasPrefix(name, "dd-telemetry-") || strings.HasPrefix(name, "dd-client-library-") || name == "datadog-container-id" || name == "datadog-entity-id" || name == "datadog-external-env" || name == "datadog-runtime-id"
		if !allowed || connectionHeader(r.Header, key) {
			continue
		}
		req.Header[key] = append([]string(nil), values...)
	}
	req.Header.Set("DD-API-KEY", string(t.key))
	response, err := t.client.Do(req)
	if err != nil {
		http.Error(w, "telemetry intake unavailable", http.StatusBadGateway)
		return
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096)) //nolint:errcheck // draining only allows connection reuse
	if hint := response.Header.Get("Retry-After"); hint != "" {
		w.Header().Set("Retry-After", hint)
	}
	code := response.StatusCode
	if code == http.StatusNotFound || code >= 300 && code < 400 {
		code = http.StatusBadGateway
	}
	w.WriteHeader(code)
}

func connectionHeader(headers http.Header, key string) bool {
	for _, value := range headers.Values("Connection") {
		for name := range strings.SplitSeq(value, ",") {
			if strings.EqualFold(strings.TrimSpace(name), key) {
				return true
			}
		}
	}
	return false
}

func telemetryUnavailable(w http.ResponseWriter) {
	w.Header().Set("Retry-After", "1")
	http.Error(w, "telemetry forwarding is saturated", http.StatusServiceUnavailable)
}
