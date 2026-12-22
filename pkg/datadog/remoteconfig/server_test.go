// Copyright The OpenTelemetry Authors
// Copyright 2026-present Datadog, Inc.
// SPDX-License-Identifier: Apache-2.0

package remoteconfig

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	configmock "github.com/DataDog/datadog-agent/pkg/config/mock"
	pbgo "github.com/DataDog/datadog-agent/pkg/proto/pbgo/core"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/confmap"
	"go.opentelemetry.io/collector/extension"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/datadog/sdk"
)

var Type = component.MustNewType("datadog")

const tracerRequest = `{"client":{"id":"client-one","is_tracer":true,"state":{"root_version":1},"products":["APM_TRACING"],"client_tracer":{"language":"java","tracer_version":"1.68.1","runtime_id":"runtime-one","service":"rc-poc","env":"test"}}}`

type fakeService struct {
	started atomic.Bool
	stopped atomic.Bool
	get     func(context.Context, *pbgo.ClientGetConfigsRequest) (*pbgo.ClientGetConfigsResponse, error)
}

func (f *fakeService) Start() { f.started.Store(true) }
func (f *fakeService) Stop() error {
	f.stopped.Store(true)
	return nil
}

func (f *fakeService) ClientGetConfigs(ctx context.Context, r *pbgo.ClientGetConfigsRequest) (*pbgo.ClientGetConfigsResponse, error) {
	if f.get != nil {
		return f.get(ctx, r)
	}
	return &pbgo.ClientGetConfigsResponse{}, nil
}

func testExtension(t *testing.T, service *fakeService) *Server {
	t.Helper()
	cfg := DefaultConfig()
	cfg.AgentVersion = "7.84.0"
	cfg.API.Key = "collector-secret"
	cfg.CacheDirectory = t.TempDir()
	return &Server{
		config: cfg, settings: extension.Settings{ID: component.NewID(Type), TelemetrySettings: componenttest.NewNopTelemetrySettings()},
		service:    service,
		newService: func(context.Context, component.Host) (remoteConfigService, error) { return service, nil },
	}
}

func TestAgentProtocol(t *testing.T) {
	targets := []byte(`{"signed":{"version":2},"signatures":[]}`)
	want := &pbgo.ClientGetConfigsResponse{
		Roots: [][]byte{[]byte("signed-root")}, Targets: targets,
		TargetFiles:   []*pbgo.File{{Path: "datadog/1/APM_TRACING/rule/hash", Raw: []byte(`{"sample_rate":0.25}`)}},
		ClientConfigs: []string{"datadog/1/APM_TRACING/rule/hash"},
	}
	service := &fakeService{get: func(ctx context.Context, r *pbgo.ClientGetConfigsRequest) (*pbgo.ClientGetConfigsResponse, error) {
		require.Equal(t, "java", r.Client.ClientTracer.Language)
		require.Equal(t, "client-one", r.Client.Id)
		require.Equal(t, []string{"APM_TRACING"}, r.Client.Products)
		_, deadline := ctx.Deadline()
		require.True(t, deadline)
		return want, nil
	}}
	e := testExtension(t, service)
	w := httptest.NewRecorder()
	e.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v0.7/config", strings.NewReader(tracerRequest)))
	require.Equal(t, http.StatusOK, w.Code)
	require.Equal(t, "application/json", w.Header().Get("Content-Type"))
	var got pbgo.ClientGetConfigsResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &got))
	require.Equal(t, want.Roots, got.Roots)
	require.Equal(t, targets, got.Targets)
	require.Equal(t, want.TargetFiles[0].Raw, got.TargetFiles[0].Raw)
	require.Equal(t, want.ClientConfigs, got.ClientConfigs)
	require.NotContains(t, w.Body.String(), "collector-secret")
}

func TestRejectedRequestsDoNotReachService(t *testing.T) {
	for _, tt := range []struct {
		name, method, path, body string
		code                     int
	}{
		{"unknown", "POST", "/v0.4/traces", tracerRequest, 404},
		{"wrong method", "GET", "/v0.7/config", tracerRequest, 405},
		{"query", "POST", "/v0.7/config?site=other", tracerRequest, 400},
		{"bad json", "POST", "/v0.7/config", "{", 400},
		{"trailing json", "POST", "/v0.7/config", tracerRequest + " {}", 400},
		{"not a tracer", "POST", "/v0.7/config", `{"client":{"is_agent":true}}`, 400},
		{"null", "POST", "/v0.7/config", "null", 400},
		{"oversize", "POST", "/v0.7/config", strings.Repeat(" ", 1025), 413},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := testExtension(t, &fakeService{get: func(context.Context, *pbgo.ClientGetConfigsRequest) (*pbgo.ClientGetConfigsResponse, error) {
				t.Fatal("invalid request reached the RC service")
				return nil, nil
			}})
			e.config.MaxRequestBodySize = 1024
			w := httptest.NewRecorder()
			e.ServeHTTP(w, httptest.NewRequest(tt.method, tt.path, strings.NewReader(tt.body)))
			require.Equal(t, tt.code, w.Code)
		})
	}
}

func TestServiceErrors(t *testing.T) {
	for _, code := range []codes.Code{codes.InvalidArgument, codes.DeadlineExceeded, codes.Unavailable, codes.Internal} {
		t.Run(code.String(), func(t *testing.T) {
			e := testExtension(t, &fakeService{get: func(context.Context, *pbgo.ClientGetConfigsRequest) (*pbgo.ClientGetConfigsResponse, error) {
				return nil, status.Error(code, "sensitive backend detail")
			}})
			w := httptest.NewRecorder()
			e.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v0.7/config", strings.NewReader(tracerRequest)))
			want := map[codes.Code]int{codes.InvalidArgument: 400, codes.DeadlineExceeded: 504, codes.Unavailable: 503, codes.Internal: 500}
			require.Equal(t, want[code], w.Code)
			require.NotContains(t, w.Body.String(), "sensitive")
		})
	}
}

func TestLifecycle(t *testing.T) {
	service := &fakeService{}
	e := testExtension(t, service)
	require.NoError(t, e.Shutdown(t.Context()))
	require.NoError(t, e.Start(t.Context(), componenttest.NewNopHost()))
	require.True(t, service.started.Load())
	require.NoError(t, e.Shutdown(t.Context()))
	require.True(t, service.stopped.Load())
}

func TestConfig(t *testing.T) {
	cfg := DefaultConfig()
	require.ErrorContains(t, ValidateConfig(cfg), "api.key")
	cfg.API.Key = "collector-secret"
	require.ErrorContains(t, ValidateConfig(cfg), "cache_directory")
	cfg.CacheDirectory = t.TempDir()
	require.NoError(t, ValidateConfig(cfg))
	cfg.API.Site = "datadoghq.com/other"
	require.ErrorContains(t, ValidateConfig(cfg), "api.site")
}

func TestCollectorConfigDecoding(t *testing.T) {
	cfg := DefaultConfig()
	cfg.API = APIConfig{Key: "collector-secret", Site: "datadoghq.eu"}
	conf := confmap.NewFromStringMap(map[string]any{
		"cache_directory":  t.TempDir(),
		"refresh_interval": "5s",
	})
	require.NoError(t, conf.Unmarshal(cfg))
	require.NoError(t, ValidateConfig(cfg))
	require.Equal(t, "datadoghq.eu", cfg.API.Site)
	require.Equal(t, 5*time.Second, cfg.RefreshInterval)
}

func TestAgentNormalization(t *testing.T) {
	e := testExtension(t, &fakeService{get: func(_ context.Context, r *pbgo.ClientGetConfigsRequest) (*pbgo.ClientGetConfigsResponse, error) {
		require.Equal(t, "bad_service", r.Client.ClientTracer.Service)
		require.Equal(t, "prod_canary", r.Client.ClientTracer.Env)
		return &pbgo.ClientGetConfigsResponse{}, nil
	}})
	body := strings.ReplaceAll(strings.ReplaceAll(tracerRequest, "rc-poc", "bad$service"), `"env":"test"`, `"env":"PROD Canary"`)
	w := httptest.NewRecorder()
	e.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v0.7/config", strings.NewReader(body)))
	require.Equal(t, 200, w.Code)
}

func TestPublishedEngineCacheLifecycle(t *testing.T) {
	set := extension.Settings{ID: component.NewID(Type), TelemetrySettings: componenttest.NewNopTelemetrySettings()}
	config := DefaultConfig()
	config.API.Key = "collector-secret"
	config.CacheDirectory = t.TempDir()
	server, err := New(set, config, configmock.New(t), "resolved-collector-host")
	require.NoError(t, err)
	e := server
	for range 2 {
		service, err := e.newService(t.Context(), componenttest.NewNopHost())
		require.NoError(t, err)
		require.NoError(t, service.Stop(), "the published engine must release the cache for reuse")
	}
}

func TestCacheClearedWhenBuildChanges(t *testing.T) {
	dir := t.TempDir()
	database := filepath.Join(dir, cacheFileName)
	require.NoError(t, clearStaleCache(dir, "collector=1 engine=a"))
	require.NoError(t, os.WriteFile(database, []byte("cache"), 0o600))
	require.NoError(t, clearStaleCache(dir, "collector=1 engine=a"))
	require.FileExists(t, database, "the same build keeps its cache")
	require.NoError(t, clearStaleCache(dir, "collector=2 engine=a"))
	require.NoFileExists(t, database, "a Collector upgrade starts from an empty cache")
	require.NoError(t, os.WriteFile(database, []byte("cache"), 0o600))
	require.NoError(t, clearStaleCache(dir, "collector=2 engine=b"))
	require.NoFileExists(t, database, "an RC engine upgrade starts from an empty cache")
	require.Contains(t, cacheVersion("0.150.0"), "collector=0.150.0 engine=")
}

func TestSharedCacheDirectoryNamesSetting(t *testing.T) {
	set := extension.Settings{ID: component.NewID(Type), TelemetrySettings: componenttest.NewNopTelemetrySettings()}
	config := DefaultConfig()
	config.API.Key = "collector-secret"
	config.CacheDirectory = t.TempDir()
	first, err := New(set, config, configmock.New(t), "collector-one")
	require.NoError(t, err)
	service, err := first.newService(t.Context(), componenttest.NewNopHost())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, service.Stop()) })
	second, err := New(set, config, configmock.New(t), "collector-two")
	require.NoError(t, err)
	_, err = second.newService(t.Context(), componenttest.NewNopHost())
	require.ErrorContains(t, err, "remote_config.cache_directory")
	require.ErrorContains(t, err, "in use by another Collector instance")
}

func TestRefreshIntervalValidation(t *testing.T) {
	for _, interval := range []time.Duration{0, 5 * time.Second, time.Minute, -time.Second, time.Second} {
		t.Run(interval.String(), func(t *testing.T) {
			cfg := DefaultConfig()
			require.Zero(t, cfg.RefreshInterval)
			cfg.API.Key = "collector-secret"
			cfg.AgentVersion = "7.84.0"
			cfg.CacheDirectory = t.TempDir()
			cfg.RefreshInterval = interval
			err := ValidateConfig(cfg)
			if interval == 0 || interval >= 5*time.Second {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, "refresh_interval")
			}
		})
	}
}

func TestAgentVersionValidation(t *testing.T) {
	for _, agentVersion := range []string{"", "6.0.0", "6.0.0+test", "0.0.0", "not-a-version", "7.84.0", "7.1000.0-otel"} {
		t.Run(agentVersion, func(t *testing.T) {
			cfg := DefaultConfig()
			cfg.API.Key = "collector-secret"
			cfg.CacheDirectory = t.TempDir()
			cfg.AgentVersion = agentVersion
			err := ValidateConfig(cfg)
			if agentVersion == "7.84.0" || agentVersion == "7.1000.0-otel" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, "Agent compatibility version")
			}
		})
	}
}

func TestResolvedHostnameRequired(t *testing.T) {
	cfg := DefaultConfig()
	cfg.API.Key = "collector-secret"
	cfg.CacheDirectory = t.TempDir()
	cfg.AgentVersion = "7.84.0"
	_, err := New(extension.Settings{}, cfg, configmock.New(t), " ")
	require.ErrorContains(t, err, "resolved Collector hostname")
}

func TestDeadlineResponseThroughSDKListener(t *testing.T) {
	e := testExtension(t, &fakeService{get: func(ctx context.Context, _ *pbgo.ClientGetConfigsRequest) (*pbgo.ClientGetConfigsResponse, error) {
		<-ctx.Done()
		return nil, status.FromContextError(ctx.Err()).Err()
	}})
	e.config.RequestTimeout = 25 * time.Millisecond
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	address := listener.Addr().String()
	require.NoError(t, listener.Close())
	config := sdk.DefaultConfig()
	config.API.Key = e.config.API.Key
	config.ServerConfig.NetAddr.Endpoint = address
	server, err := sdk.New(e.settings, config, e.Route())
	require.NoError(t, err)
	require.NoError(t, server.Start(t.Context(), componenttest.NewNopHost()))
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 5*time.Second)
		defer cancel()
		require.NoError(t, server.Shutdown(ctx))
	})
	client := &http.Client{Timeout: 3 * time.Second}
	response, err := client.Post("http://"+address+"/v0.7/config", "application/json", strings.NewReader(tracerRequest))
	require.NoError(t, err)
	require.NoError(t, response.Body.Close())
	require.Equal(t, http.StatusGatewayTimeout, response.StatusCode)
}
