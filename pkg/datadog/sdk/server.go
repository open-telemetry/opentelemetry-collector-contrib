// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package sdk // import "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/datadog/sdk"

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"slices"
	"strings"
	"time"

	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componentstatus"
	"go.opentelemetry.io/collector/extension"
)

// Route adds a capability whose handler and optional component share the SDK listener.
type Route struct {
	Path    string
	Method  string
	Timeout time.Duration
	Handler http.Handler
	// Component starts before serving and stops after requests drain.
	Component extension.Extension
	// Prefix matches every request path below Path, which must end with "/".
	Prefix bool
	// AllowQuery accepts query parameters, which are otherwise rejected.
	AllowQuery bool
}

func (r *Route) matches(path string) bool {
	if r.Prefix {
		return len(path) > len(r.Path) && strings.HasPrefix(path, r.Path)
	}
	return path == r.Path
}

type sdkServer struct {
	config   *Config
	settings extension.Settings
	routes   []Route
	started  []extension.Extension
	server   *http.Server
	listener net.Listener
	cancel   context.CancelFunc
	done     chan struct{}
}

// New creates a listener for the supplied SDK routes.
func New(set extension.Settings, c *Config, routes ...Route) (extension.Extension, error) {
	if err := ValidateConfig(c); err != nil {
		return nil, err
	}
	if len(routes) == 0 {
		return nil, errors.New("at least one SDK capability must be enabled")
	}
	routes = append(slices.Clone(routes), newTelemetryRoute(c))
	seen := map[string]bool{"/info": true}
	for _, route := range routes {
		if !strings.HasPrefix(route.Path, "/") || strings.ContainsAny(route.Path, "?#") || seen[route.Path] || route.Method == "" || route.Timeout <= 0 || route.Handler == nil {
			return nil, errors.New("SDK routes require a unique path, method, positive timeout and handler")
		}
		if route.Prefix && !strings.HasSuffix(route.Path, "/") {
			return nil, errors.New("SDK prefix routes must end with /")
		}
		seen[route.Path] = true
	}
	config := *c
	s := &sdkServer{config: &config, settings: set, routes: routes}

	return s, nil
}

// route returns the exact match for path, or else the longest matching prefix.
func (s *sdkServer) route(path string) *Route {
	var selected *Route
	for i := range s.routes {
		route := &s.routes[i]
		if !route.matches(path) {
			continue
		}
		if !route.Prefix {
			return route
		}
		if selected == nil || len(route.Path) > len(selected.Path) {
			selected = route
		}
	}
	return selected
}

func (s *sdkServer) timeout(path string) time.Duration {
	if route := s.route(path); route != nil {
		return route.Timeout
	}
	return 5 * time.Second
}

func (s *sdkServer) Start(ctx context.Context, host component.Host) error {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.TimeoutHandler(http.HandlerFunc(s.serveHTTP), s.timeout(r.URL.Path), "SDK request timed out").ServeHTTP(w, r)
	})
	config := s.config.ServerConfig
	server, err := config.ToServer(ctx, host.GetExtensions(), s.settings.TelemetrySettings, handler)
	if err != nil {
		return err
	}
	listener, err := config.ToListener(ctx)
	if err != nil {
		return err
	}
	lifetime, cancel := context.WithCancel(context.Background())
	cleanup := func() error {
		cancel()
		var errs error
		for _, started := range slices.Backward(s.started) {
			errs = errors.Join(errs, started.Shutdown(ctx))
		}
		s.started = nil
		_ = listener.Close()
		return errs
	}
	for _, route := range s.routes {
		if route.Component != nil {
			if err := route.Component.Start(lifetime, host); err != nil {
				return errors.Join(err, cleanup())
			}
			s.started = append(s.started, route.Component)
		}
	}
	s.server, s.listener, s.cancel, s.done = server, listener, cancel, make(chan struct{})
	go func() {
		defer close(s.done)
		if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			componentstatus.ReportStatus(host, componentstatus.NewFatalErrorEvent(err))
		}
	}()
	return nil
}

func (s *sdkServer) Shutdown(ctx context.Context) error {
	if s.server == nil {
		return nil
	}
	s.cancel()
	err := s.server.Shutdown(ctx)
	if err != nil {
		_ = s.server.Close()
	}
	<-s.done
	for _, started := range slices.Backward(s.started) {
		err = errors.Join(err, started.Shutdown(ctx))
	}
	s.started = nil
	return err
}

func (s *sdkServer) serveHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var method string
	var selected *Route
	switch r.URL.Path {
	case "/info":
		method = http.MethodGet
	default:
		selected = s.route(r.URL.Path)
		if selected == nil {
			http.NotFound(w, r)
			return
		}
		method = selected.Method
	}
	if (r.URL.RawQuery != "" || r.URL.ForceQuery) && (selected == nil || !selected.AllowQuery) {
		http.Error(w, "query parameters are not supported", http.StatusBadRequest)
		return
	}
	if r.Method != method {
		w.Header().Set("Allow", method)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if r.URL.Path == "/info" {
		endpoints := make([]string, 0, len(s.routes)+1)
		for _, route := range s.routes {
			path := route.Path
			if path == telemetryPath {
				path = telemetryDiscoveryPath
			}
			endpoints = append(endpoints, path)
		}
		body, err := json.Marshal(map[string]any{"version": s.config.Version, "endpoints": endpoints})
		if err != nil {
			http.Error(w, "could not encode SDK capabilities", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body) //nolint:errcheck // the response is committed; a failed write means the SDK disconnected
		return
	}
	selected.Handler.ServeHTTP(w, r)
}
