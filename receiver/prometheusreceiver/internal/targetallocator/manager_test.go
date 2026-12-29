// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package targetallocator

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/common/promslog"
	promconfig "github.com/prometheus/prometheus/config"
	"github.com/prometheus/prometheus/discovery"
	"github.com/prometheus/prometheus/scrape"
	"github.com/prometheus/prometheus/util/teststorage"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/featuregate"
	"go.opentelemetry.io/collector/receiver/receivertest"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/common/boundedio"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/prometheusreceiver/internal/metadata"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/prometheusreceiver/internal/sharedpromconfig"
)

func TestNewManager(t *testing.T) {
	cfg := &Config{
		Interval:    30 * time.Second,
		CollectorID: "test-collector",
	}
	promCfg := sharedpromconfig.NewConfig(&promconfig.Config{
		ScrapeConfigs: []*promconfig.ScrapeConfig{
			{JobName: "test-job"},
		},
	})

	manager := NewManager(receivertest.NewNopSettings(metadata.Type), cfg, promCfg)

	assert.NotNil(t, manager)
	assert.Equal(t, cfg, manager.cfg)
	assert.Equal(t, promCfg, manager.promCfg)
	assert.NotNil(t, manager.shutdown)
	assert.NotNil(t, manager.configUpdateCount)
	assert.Len(t, manager.initialScrapeConfigs, 1)
}

func TestManagerShutdown(t *testing.T) {
	// Create a mock target allocator server
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		if r.URL.Path == "/scrape_configs" {
			_, _ = w.Write([]byte("{}"))
		}
	}))
	defer server.Close()

	cfg := &Config{
		Interval:    100 * time.Millisecond,
		CollectorID: "test-collector",
	}
	cfg.ClientConfig.Endpoint = server.URL
	promCfg, err := promconfig.Load("", nil)
	require.NoError(t, err)

	// Create a logger with observer to capture logs
	core, logs := observer.New(zapcore.InfoLevel)
	logger := zap.New(core)
	settings := receivertest.NewNopSettings(metadata.Type)
	settings.Logger = logger

	manager := NewManager(settings, cfg, sharedpromconfig.NewConfig(promCfg))

	// Start the manager so the goroutine is running
	ctx := t.Context()

	// Initialize Prometheus managers using the same pattern as manager_test.go
	promLogger := promslog.NewNopLogger()
	reg := prometheus.NewRegistry()
	sdMetrics, err := discovery.CreateAndRegisterSDMetrics(reg)
	require.NoError(t, err)
	discoveryManager := discovery.NewManager(ctx, promLogger, reg, sdMetrics)
	require.NotNil(t, discoveryManager)

	store := teststorage.New(t)
	scrapeManager, err := scrape.NewManager(&scrape.Options{}, promLogger, nil, nil, store, reg)
	require.NoError(t, err)
	defer scrapeManager.Stop()

	err = manager.Start(ctx, componenttest.NewNopHost(), scrapeManager, discoveryManager)
	require.NoError(t, err)

	// Shutdown the manager. This blocks until the goroutine exits,
	// which logs "Stopping target allocator" before returning.
	manager.Shutdown()

	logEntries := logs.FilterMessage("Stopping target allocator")
	require.Positive(t, logEntries.Len(), "expected shutdown log message")
}

func TestInstantiateShard(t *testing.T) {
	tests := []struct {
		name     string
		input    []byte
		envVar   string
		expected []byte
		setEnv   bool
	}{
		{
			name:     "shard environment variable set",
			input:    []byte("replica-$(SHARD)"),
			envVar:   "5",
			expected: []byte("replica-5"),
			setEnv:   true,
		},
		{
			name:     "shard environment variable not set",
			input:    []byte("replica-$(SHARD)"),
			expected: []byte("replica-0"),
			setEnv:   false,
		},
		{
			name:     "multiple shard placeholders",
			input:    []byte("job-$(SHARD)-replica-$(SHARD)"),
			envVar:   "3",
			expected: []byte("job-3-replica-3"),
			setEnv:   true,
		},
		{
			name:     "no shard placeholder",
			input:    []byte("static-config"),
			expected: []byte("static-config"),
			setEnv:   false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var lookup func(string) (string, bool)
			if tt.setEnv {
				lookup = func(_ string) (string, bool) {
					return tt.envVar, true
				}
			} else {
				lookup = func(_ string) (string, bool) {
					return "", false
				}
			}

			result := instantiateShard(tt.input, lookup)
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestGetScrapeConfigsResponse_InvalidURL(t *testing.T) {
	httpClient := &http.Client{}
	invalidURL := "://invalid-url"

	_, err := getScrapeConfigsResponse(httpClient, invalidURL)
	assert.Error(t, err)
}

func TestGetScrapeConfigsResponse_HTTPError(t *testing.T) {
	// Create a test server that returns an error
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()

	httpClient := &http.Client{}

	config, err := getScrapeConfigsResponse(httpClient, server.URL)
	// This should succeed in reading the response but return empty config
	assert.NoError(t, err)
	assert.Empty(t, config)
}

func TestGetScrapeConfigsResponse_InvalidYAML(t *testing.T) {
	// Create a test server that returns invalid YAML
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("invalid: yaml: content: [[["))
	}))
	defer server.Close()

	httpClient := &http.Client{}

	_, err := getScrapeConfigsResponse(httpClient, server.URL)
	assert.Error(t, err)
}

func TestGetScrapeConfigsResponse_TooLarge(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		chunk := make([]byte, 64<<10)
		for written := 0; written < maxScrapeConfigsResponseSize; written += len(chunk) {
			if _, err := w.Write(chunk); err != nil {
				return
			}
		}
		_, _ = w.Write([]byte{0})
	}))
	defer server.Close()

	config, err := getScrapeConfigsResponse(server.Client(), server.URL)
	require.ErrorIs(t, err, boundedio.ErrTooLarge)
	assert.Nil(t, config)
}

func TestSyncOpenMetrics2Warnings(t *testing.T) {
	prev := metadata.ReceiverPrometheusEnableOpenMetrics2FeatureGate.IsEnabled()
	require.NoError(t, featuregate.GlobalRegistry().Set(metadata.ReceiverPrometheusEnableOpenMetrics2FeatureGate.ID(), false))
	t.Cleanup(func() {
		require.NoError(t, featuregate.GlobalRegistry().Set(metadata.ReceiverPrometheusEnableOpenMetrics2FeatureGate.ID(), prev))
	})

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/scrape_configs" {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`ta-om2-job:
  job_name: ta-om2-job
  scrape_protocols: [OpenMetricsText2.0.0]
  fallback_scrape_protocol: OpenMetricsText2.0.0
`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()

	cfg := &Config{
		Interval:    30 * time.Second,
		CollectorID: "test-collector",
	}
	cfg.ClientConfig.Endpoint = server.URL
	promCfg, err := promconfig.Load("", nil)
	require.NoError(t, err)

	core, logs := observer.New(zapcore.WarnLevel)
	settings := receivertest.NewNopSettings(metadata.Type)
	settings.Logger = zap.New(core)

	manager := NewManager(settings, cfg, sharedpromconfig.NewConfig(promCfg))

	promLogger := promslog.NewNopLogger()
	reg := prometheus.NewRegistry()
	sdMetrics, err := discovery.CreateAndRegisterSDMetrics(reg)
	require.NoError(t, err)
	discoveryManager := discovery.NewManager(t.Context(), promLogger, reg, sdMetrics)
	store := teststorage.New(t)
	scrapeManager, err := scrape.NewManager(&scrape.Options{}, promLogger, nil, nil, store, reg)
	require.NoError(t, err)
	defer scrapeManager.Stop()

	manager.discoveryManager = discoveryManager
	manager.scrapeManager = scrapeManager

	_, err = manager.sync(0, server.Client())
	require.NoError(t, err)

	msgs := make([]string, 0, logs.Len())
	for _, entry := range logs.All() {
		msgs = append(msgs, entry.Message)
	}
	assert.Equal(t, []string{
		"OpenMetricsText2.0.0 is configured in scrape_protocols, but the feature gate is disabled; OpenMetrics 2.0 responses will fall back to fallback_scrape_protocol (or fail if none is configured)",
		"fallback_scrape_protocol OpenMetricsText2.0.0 is not supported by the pinned Prometheus scrape library and currently falls back to OpenMetrics 1.0",
	}, msgs)
}

func TestSyncRotatedScrapeCredentials(t *testing.T) {
	for _, tc := range []struct {
		name  string
		auth  func(string) map[string]any
		value func(*promconfig.ScrapeConfig) string
	}{
		{
			name: "bearer token",
			auth: func(value string) map[string]any {
				return map[string]any{"authorization": map[string]string{"credentials": value}}
			},
			value: func(cfg *promconfig.ScrapeConfig) string {
				return string(cfg.HTTPClientConfig.Authorization.Credentials)
			},
		},
		{
			name: "basic auth password",
			auth: func(value string) map[string]any {
				return map[string]any{"basic_auth": map[string]string{"username": "test", "password": value}}
			},
			value: func(cfg *promconfig.ScrapeConfig) string { return string(cfg.HTTPClientConfig.BasicAuth.Password) },
		},
		{
			name: "proxy URL password",
			auth: func(value string) map[string]any {
				return map[string]any{"proxy_url": "http://test:" + value + "@proxy.example"}
			},
			value: func(cfg *promconfig.ScrapeConfig) string {
				password, _ := cfg.HTTPClientConfig.ProxyURL.User.Password()
				return password
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var credential atomic.Value
			credential.Store("first")
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				job := tc.auth(credential.Load().(string))
				job["job_name"] = "test"
				_ = json.NewEncoder(w).Encode(map[string]any{"test": job})
			}))
			defer server.Close()

			cfg := &Config{CollectorID: "collector"}
			cfg.ClientConfig.Endpoint = server.URL
			promCfg, err := promconfig.Load("", nil)
			require.NoError(t, err)
			m := NewManager(receivertest.NewNopSettings(metadata.Type), cfg, sharedpromconfig.NewConfig(promCfg))
			m.scrapeManager, m.discoveryManager = initPrometheusManagers(t.Context(), t)
			defer m.scrapeManager.Stop()

			var hash uint64
			for _, poll := range []struct {
				credential string
				updates    int64
			}{{"first", 1}, {"second", 2}, {"second", 2}} {
				credential.Store(poll.credential)
				hash, err = m.sync(hash, server.Client())
				require.NoError(t, err)
				jobs := m.promCfg.Get().ScrapeConfigs
				require.Len(t, jobs, 1)
				require.Equal(t, poll.credential, tc.value(jobs[0]))
				require.Equal(t, poll.updates, m.configUpdateCount.Load())
			}
		})
	}
}

func initPrometheusManagers(ctx context.Context, t *testing.T) (*scrape.Manager, *discovery.Manager) {
	logger := promslog.NewNopLogger()
	reg := prometheus.NewRegistry()
	sdMetrics, err := discovery.CreateAndRegisterSDMetrics(reg)
	require.NoError(t, err)
	discoveryManager := discovery.NewManager(ctx, logger, reg, sdMetrics)
	require.NotNil(t, discoveryManager)

	store := teststorage.New(t)
	scrapeManager, err := scrape.NewManager(&scrape.Options{}, logger, nil, store, nil, reg)
	require.NoError(t, err)
	return scrapeManager, discoveryManager
}
