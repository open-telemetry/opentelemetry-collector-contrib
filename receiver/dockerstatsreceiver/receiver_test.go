// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build !windows

// The golden files were captured from a Linux daemon. The Windows build uses a different
// CPU formula and memory fields, so the expected values do not match there.

package dockerstatsreceiver

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	ctypes "github.com/moby/moby/api/types/container"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/featuregate"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/receiver/receivertest"
	"go.opentelemetry.io/collector/scraper/scraperhelper"
	"go.opentelemetry.io/collector/strmatch"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/docker"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/golden"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/pdatatest/pmetrictest"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/dockerstatsreceiver/internal/metadata"
)

var (
	allMetricsEnabled = func() metadata.MetricsConfig {
		cfg := metadata.DefaultMetricsConfig()
		cfg.ContainerBlockioIoMergedRecursive.Enabled = true
		cfg.ContainerBlockioIoQueuedRecursive.Enabled = true
		cfg.ContainerBlockioIoServiceBytesRecursive.Enabled = true
		cfg.ContainerBlockioIoServiceTimeRecursive.Enabled = true
		cfg.ContainerBlockioIoServicedRecursive.Enabled = true
		cfg.ContainerBlockioIoTimeRecursive.Enabled = true
		cfg.ContainerBlockioIoWaitTimeRecursive.Enabled = true
		cfg.ContainerBlockioSectorsRecursive.Enabled = true
		cfg.ContainerCPULimit.Enabled = true
		cfg.ContainerCPUShares.Enabled = true
		cfg.ContainerCPUUtilization.Enabled = true
		cfg.ContainerCPUThrottlingDataPeriods.Enabled = true
		cfg.ContainerCPUThrottlingDataThrottledPeriods.Enabled = true
		cfg.ContainerCPUThrottlingDataThrottledTime.Enabled = true
		cfg.ContainerCPUTime.Enabled = true
		cfg.ContainerCPUUsage.Enabled = true
		cfg.ContainerCPUUsageKernelmode.Enabled = true
		cfg.ContainerCPUUsagePercpu.Enabled = true
		cfg.ContainerCPUUsageSystem.Enabled = true
		cfg.ContainerCPUUsageTotal.Enabled = true
		cfg.ContainerCPUUsageUsermode.Enabled = true
		cfg.ContainerCPULogicalCount.Enabled = true
		cfg.ContainerDiskIo.Enabled = true
		cfg.ContainerMemoryAvailable.Enabled = true
		cfg.ContainerMemoryActiveAnon.Enabled = true
		cfg.ContainerMemoryActiveFile.Enabled = true
		cfg.ContainerMemoryAnon.Enabled = true
		cfg.ContainerMemoryCache.Enabled = true
		cfg.ContainerMemoryDirty.Enabled = true
		cfg.ContainerMemoryFails.Enabled = true
		cfg.ContainerMemoryFile.Enabled = true
		cfg.ContainerMemoryHierarchicalMemoryLimit.Enabled = true
		cfg.ContainerMemoryHierarchicalMemswLimit.Enabled = true
		cfg.ContainerMemoryInactiveAnon.Enabled = true
		cfg.ContainerMemoryInactiveFile.Enabled = true
		cfg.ContainerMemoryMappedFile.Enabled = true
		cfg.ContainerMemoryPagingFaultsV1.Enabled = true
		cfg.ContainerMemoryPercent.Enabled = true
		cfg.ContainerMemoryPgfault.Enabled = true
		cfg.ContainerMemoryPgmajfault.Enabled = true
		cfg.ContainerMemoryPgpgin.Enabled = true
		cfg.ContainerMemoryPgpgout.Enabled = true
		cfg.ContainerMemoryRss.Enabled = true
		cfg.ContainerMemoryRssHuge.Enabled = true
		cfg.ContainerMemoryTotalActiveAnon.Enabled = true
		cfg.ContainerMemoryTotalActiveFile.Enabled = true
		cfg.ContainerMemoryTotalCache.Enabled = true
		cfg.ContainerMemoryTotalDirty.Enabled = true
		cfg.ContainerMemoryTotalInactiveAnon.Enabled = true
		cfg.ContainerMemoryTotalInactiveFile.Enabled = true
		cfg.ContainerMemoryTotalMappedFile.Enabled = true
		cfg.ContainerMemoryTotalPgfault.Enabled = true
		cfg.ContainerMemoryTotalPgmajfault.Enabled = true
		cfg.ContainerMemoryTotalPgpgin.Enabled = true
		cfg.ContainerMemoryTotalPgpgout.Enabled = true
		cfg.ContainerMemoryTotalRss.Enabled = true
		cfg.ContainerMemoryTotalRssHuge.Enabled = true
		cfg.ContainerMemoryTotalUnevictable.Enabled = true
		cfg.ContainerMemoryTotalWriteback.Enabled = true
		cfg.ContainerMemoryUnevictable.Enabled = true
		cfg.ContainerMemoryUsage.Enabled = true
		cfg.ContainerMemoryUsageLimit.Enabled = true
		cfg.ContainerMemoryUsageMax.Enabled = true
		cfg.ContainerMemoryUsageTotal.Enabled = true
		cfg.ContainerMemoryWorkingSet.Enabled = true
		cfg.ContainerMemoryWriteback.Enabled = true
		cfg.ContainerNetworkIo.Enabled = true
		cfg.ContainerNetworkIoUsageRxBytes.Enabled = true
		cfg.ContainerNetworkIoUsageRxDropped.Enabled = true
		cfg.ContainerNetworkIoUsageRxErrors.Enabled = true
		cfg.ContainerNetworkIoUsageRxPackets.Enabled = true
		cfg.ContainerNetworkIoUsageTxBytes.Enabled = true
		cfg.ContainerNetworkIoUsageTxDropped.Enabled = true
		cfg.ContainerNetworkIoUsageTxErrors.Enabled = true
		cfg.ContainerNetworkIoUsageTxPackets.Enabled = true
		cfg.ContainerPidsCount.Enabled = true
		cfg.ContainerPidsLimit.Enabled = true
		cfg.ContainerStateHealthStatus.Enabled = true
		cfg.ContainerRestarts.Enabled = true
		cfg.ContainerUptime.Enabled = true
		cfg.ContainerStateStatus.Enabled = true
		return cfg
	}()

	resourceAttributeEnabled     = metadata.ResourceAttributeConfig{Enabled: true}
	allResourceAttributesEnabled = metadata.ResourceAttributesConfig{
		ContainerCommandLine: resourceAttributeEnabled,
		ContainerHostname:    resourceAttributeEnabled,
		ContainerID:          resourceAttributeEnabled,
		ContainerImageID:     resourceAttributeEnabled,
		ContainerImageName:   resourceAttributeEnabled,
		ContainerName:        resourceAttributeEnabled,
		ContainerRuntime:     resourceAttributeEnabled,
	}
)

func TestClientOptions(t *testing.T) {
	tests := []struct {
		name        string
		endpoint    string
		expectEnv   bool
		description string
	}{
		{
			name:        "Empty endpoint, DOCKER_HOST set",
			endpoint:    "",
			expectEnv:   true,
			description: "Should append WithHostFromEnv() when Endpoint is empty.",
		},
		{
			name:        "Config endpoint set, DOCKER_HOST ignored",
			endpoint:    "tcp://config:1234",
			expectEnv:   false,
			description: "Should not append WithHostFromEnv() when Endpoint is set.",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			config := &Config{
				Config: docker.Config{
					Endpoint: tt.endpoint,
				},
			}

			receiver := &metricsReceiver{config: config}
			opts := receiver.clientOptions()

			// If expectEnv is true, opts should not be empty
			assert.Equal(t, tt.expectEnv, len(opts) > 0, tt.description)
		})
	}
}

func TestNewReceiver(t *testing.T) {
	cfg := &Config{
		ControllerConfig: scraperhelper.ControllerConfig{
			CollectionInterval: 1 * time.Second,
		},
		Config: docker.Config{
			Endpoint:         "unix:///run/some.sock",
			DockerAPIVersion: defaultDockerAPIVersion,
		},
	}
	mr := newMetricsReceiver(receivertest.NewNopSettings(metadata.Type), cfg)
	assert.NotNil(t, mr)
}

func TestErrorsInStart(t *testing.T) {
	unreachable := "unix:///not/a/thing.sock"
	cfg := &Config{
		ControllerConfig: scraperhelper.ControllerConfig{
			CollectionInterval: 1 * time.Second,
		},
		Config: docker.Config{
			Endpoint:         unreachable,
			DockerAPIVersion: defaultDockerAPIVersion,
		},
	}
	recv := newMetricsReceiver(receivertest.NewNopSettings(metadata.Type), cfg)
	assert.NotNil(t, recv)

	cfg.Config.Endpoint = "..not/a/valid/endpoint"
	err := recv.start(t.Context(), componenttest.NewNopHost())
	assert.ErrorContains(t, err, "unable to parse docker host")

	cfg.Config.Endpoint = unreachable
	err = recv.start(t.Context(), componenttest.NewNopHost())
	assert.ErrorContains(t, err, "context deadline exceeded")
}

// setGateForTest sets a feature gate for the duration of the test.
func setGateForTest(t *testing.T, gate *featuregate.Gate, enabled bool) {
	original := gate.IsEnabled()
	require.NoError(t, featuregate.GlobalRegistry().Set(gate.ID(), enabled))
	t.Cleanup(func() {
		require.NoError(t, featuregate.GlobalRegistry().Set(gate.ID(), original))
	})
}

func TestScrapeV2(t *testing.T) {
	// Emit the semantic convention metrics alongside the legacy ones so the
	// golden files cover both.
	setGateForTest(t, metadata.ReceiverDockerStatsEmitV1ContainerConventionsFeatureGate, true)
	// test docker client works with both minimum supported version, and default version
	for _, dockerAPIVersion := range []string{minimumRequiredDockerAPIVersion, defaultDockerAPIVersion} {
		testCases := []struct {
			desc                string
			expectedMetricsFile string
			mockDockerEngine    func(t *testing.T) *httptest.Server
			cfgBuilder          *testConfigBuilder
		}{
			{
				desc:                "scrapeV2_single_container",
				expectedMetricsFile: filepath.Join(mockFolder, "single_container", "expected_metrics.yaml"),
				mockDockerEngine: func(t *testing.T) *httptest.Server {
					t.Helper()
					containerID := "10b703fb312b25e8368ab5a3bce3a1610d1cee5d71a94920f1a7adbc5b0cb326"
					mockServer, err := dockerMockServer(&map[string]string{
						"/v" + dockerAPIVersion + "/containers/json":                      filepath.Join(mockFolder, "single_container", "containers.json"),
						"/v" + dockerAPIVersion + "/containers/" + containerID + "/json":  filepath.Join(mockFolder, "single_container", "container.json"),
						"/v" + dockerAPIVersion + "/containers/" + containerID + "/stats": filepath.Join(mockFolder, "single_container", "stats.json"),
					})
					require.NoError(t, err)
					return mockServer
				},
				cfgBuilder: newTestConfigBuilder().
					withDefaultLabels().
					withMetrics(allMetricsEnabled).
					withAPIVersion(dockerAPIVersion),
			},
			{
				desc:                "scrapeV2_two_containers",
				expectedMetricsFile: filepath.Join(mockFolder, "two_containers", "expected_metrics.yaml"),
				mockDockerEngine: func(t *testing.T) *httptest.Server {
					t.Helper()
					containerIDs := []string{
						"89d28931fd8b95c8806343a532e9e76bf0a0b76ee8f19452b8f75dee1ebcebb7",
						"a359c0fc87c546b42d2ad32db7c978627f1d89b49cb3827a7b19ba97a1febcce",
					}
					mockServer, err := dockerMockServer(&map[string]string{
						"/v" + dockerAPIVersion + "/containers/json":                          filepath.Join(mockFolder, "two_containers", "containers.json"),
						"/v" + dockerAPIVersion + "/containers/" + containerIDs[0] + "/json":  filepath.Join(mockFolder, "two_containers", "container1.json"),
						"/v" + dockerAPIVersion + "/containers/" + containerIDs[1] + "/json":  filepath.Join(mockFolder, "two_containers", "container2.json"),
						"/v" + dockerAPIVersion + "/containers/" + containerIDs[0] + "/stats": filepath.Join(mockFolder, "two_containers", "stats1.json"),
						"/v" + dockerAPIVersion + "/containers/" + containerIDs[1] + "/stats": filepath.Join(mockFolder, "two_containers", "stats2.json"),
					})
					require.NoError(t, err)
					return mockServer
				},
				cfgBuilder: newTestConfigBuilder().
					withDefaultLabels().
					withMetrics(allMetricsEnabled).
					withLabelMatchers(strmatch.Config{Regex: ".*"}).
					withAPIVersion(dockerAPIVersion),
			},
			{
				desc:                "scrapeV2_no_pids_stats",
				expectedMetricsFile: filepath.Join(mockFolder, "no_pids_stats", "expected_metrics.yaml"),
				mockDockerEngine: func(t *testing.T) *httptest.Server {
					t.Helper()
					containerID := "10b703fb312b25e8368ab5a3bce3a1610d1cee5d71a94920f1a7adbc5b0cb326"
					mockServer, err := dockerMockServer(&map[string]string{
						"/v" + dockerAPIVersion + "/containers/json":                      filepath.Join(mockFolder, "no_pids_stats", "containers.json"),
						"/v" + dockerAPIVersion + "/containers/" + containerID + "/json":  filepath.Join(mockFolder, "no_pids_stats", "container.json"),
						"/v" + dockerAPIVersion + "/containers/" + containerID + "/stats": filepath.Join(mockFolder, "no_pids_stats", "stats.json"),
					})
					require.NoError(t, err)
					return mockServer
				},
				cfgBuilder: newTestConfigBuilder().
					withDefaultLabels().
					withMetrics(allMetricsEnabled).
					withLabelMatchers(strmatch.Config{Regex: ".*"}).
					withAPIVersion(dockerAPIVersion),
			},
			{
				desc:                "scrapeV2_pid_stats_max",
				expectedMetricsFile: filepath.Join(mockFolder, "pids_stats_max", "expected_metrics.yaml"),
				mockDockerEngine: func(t *testing.T) *httptest.Server {
					t.Helper()
					containerID := "78de07328afff50a9777b07dd36a28c709dffe081baaf67235db618843399643"
					mockServer, err := dockerMockServer(&map[string]string{
						"/v" + dockerAPIVersion + "/containers/json":                      filepath.Join(mockFolder, "pids_stats_max", "containers.json"),
						"/v" + dockerAPIVersion + "/containers/" + containerID + "/json":  filepath.Join(mockFolder, "pids_stats_max", "container.json"),
						"/v" + dockerAPIVersion + "/containers/" + containerID + "/stats": filepath.Join(mockFolder, "pids_stats_max", "stats.json"),
					})
					require.NoError(t, err)
					return mockServer
				},
				cfgBuilder: newTestConfigBuilder().
					withDefaultLabels().
					withMetrics(allMetricsEnabled).
					withAPIVersion(dockerAPIVersion),
			},
			{
				desc:                "scrapeV2_cpu_limit",
				expectedMetricsFile: filepath.Join(mockFolder, "cpu_limit", "expected_metrics.yaml"),
				mockDockerEngine: func(t *testing.T) *httptest.Server {
					t.Helper()
					containerID := "9b842c47c1c3e4ee931e2c9713cf4e77aa09acc2201aea60fba04b6dbba6c674"
					mockServer, err := dockerMockServer(&map[string]string{
						"/v" + dockerAPIVersion + "/containers/json":                      filepath.Join(mockFolder, "cpu_limit", "containers.json"),
						"/v" + dockerAPIVersion + "/containers/" + containerID + "/json":  filepath.Join(mockFolder, "cpu_limit", "container.json"),
						"/v" + dockerAPIVersion + "/containers/" + containerID + "/stats": filepath.Join(mockFolder, "cpu_limit", "stats.json"),
					})
					require.NoError(t, err)
					return mockServer
				},
				cfgBuilder: newTestConfigBuilder().
					withDefaultLabels().
					withMetrics(allMetricsEnabled).
					withAPIVersion(dockerAPIVersion),
			},
			{
				desc:                "cgroups_v2_container",
				expectedMetricsFile: filepath.Join(mockFolder, "cgroups_v2", "expected_metrics.yaml"),
				mockDockerEngine: func(t *testing.T) *httptest.Server {
					containerID := "f97ed5bca0a5a0b85bfd52c4144b96174e825c92a138bc0458f0e196f2c7c1b4"
					mockServer, err := dockerMockServer(&map[string]string{
						"/v" + dockerAPIVersion + "/containers/json":                      filepath.Join(mockFolder, "cgroups_v2", "containers.json"),
						"/v" + dockerAPIVersion + "/containers/" + containerID + "/json":  filepath.Join(mockFolder, "cgroups_v2", "container.json"),
						"/v" + dockerAPIVersion + "/containers/" + containerID + "/stats": filepath.Join(mockFolder, "cgroups_v2", "stats.json"),
					})
					require.NoError(t, err)
					return mockServer
				},
				cfgBuilder: newTestConfigBuilder().
					withDefaultLabels().
					withMetrics(allMetricsEnabled).
					withAPIVersion(dockerAPIVersion),
			},
			{
				desc:                "scrapeV2_single_container_with_optional_resource_attributes",
				expectedMetricsFile: filepath.Join(mockFolder, "single_container_with_optional_resource_attributes", "expected_metrics.yaml"),
				mockDockerEngine: func(t *testing.T) *httptest.Server {
					containerID := "73364842ef014441cac89fed05df19463b1230db25a31252cdf82e754f1ec581"
					mockServer, err := dockerMockServer(&map[string]string{
						"/v" + dockerAPIVersion + "/containers/json":                      filepath.Join(mockFolder, "single_container_with_optional_resource_attributes", "containers.json"),
						"/v" + dockerAPIVersion + "/containers/" + containerID + "/json":  filepath.Join(mockFolder, "single_container_with_optional_resource_attributes", "container.json"),
						"/v" + dockerAPIVersion + "/containers/" + containerID + "/stats": filepath.Join(mockFolder, "single_container_with_optional_resource_attributes", "stats.json"),
					})
					require.NoError(t, err)
					return mockServer
				},
				cfgBuilder: newTestConfigBuilder().
					withDefaultLabels().
					withMetrics(allMetricsEnabled).
					withResourceAttributes(allResourceAttributesEnabled).
					withLabelMatchers(strmatch.Config{Strict: "app"}).
					withAPIVersion(dockerAPIVersion),
			},
		}
		for _, tc := range testCases {
			t.Run(tc.desc, func(t *testing.T) {
				mockDockerEngine := tc.mockDockerEngine(t)
				defer mockDockerEngine.Close()

				receiver := newMetricsReceiver(
					receivertest.NewNopSettings(metadata.Type), tc.cfgBuilder.withEndpoint(mockDockerEngine.URL).build(),
				)
				err := receiver.start(t.Context(), componenttest.NewNopHost())
				require.NoError(t, err)
				defer func() { require.NoError(t, receiver.shutdown(t.Context())) }()

				actualMetrics, err := receiver.scrapeV2(t.Context())
				require.NoError(t, err)

				// Uncomment to regenerate 'expected_metrics.yaml' files
				// golden.WriteMetrics(t, tc.expectedMetricsFile, actualMetrics)

				expectedMetrics, err := golden.ReadMetrics(tc.expectedMetricsFile)

				assert.NoError(t, err)
				assert.NoError(t, pmetrictest.CompareMetrics(expectedMetrics, actualMetrics,
					pmetrictest.IgnoreMetricDataPointsOrder(),
					pmetrictest.IgnoreResourceMetricsOrder(),
					pmetrictest.IgnoreStartTimestamp(),
					pmetrictest.IgnoreTimestamp(),
					pmetrictest.IgnoreMetricValues(
						"container.uptime", // value depends on time.Now(), making it unpredictable as far as tests go
					),
				))
			})
		}
	}
}

// TestScrapeV2Streaming verifies that with stream_stats enabled the scraper reads
// stats from the persistent stream cache once the first frame has been delivered.
func TestScrapeV2Streaming(t *testing.T) {
	setGateForTest(t, metadata.ReceiverDockerStatsEmitV1ContainerConventionsFeatureGate, true)
	dockerAPIVersion := defaultDockerAPIVersion
	containerID := "10b703fb312b25e8368ab5a3bce3a1610d1cee5d71a94920f1a7adbc5b0cb326"
	mockDockerEngine, err := dockerMockServer(&map[string]string{
		"/v" + dockerAPIVersion + "/containers/json":                      filepath.Join(mockFolder, "single_container", "containers.json"),
		"/v" + dockerAPIVersion + "/containers/" + containerID + "/json":  filepath.Join(mockFolder, "single_container", "container.json"),
		"/v" + dockerAPIVersion + "/containers/" + containerID + "/stats": filepath.Join(mockFolder, "single_container", "stats.json"),
	})
	require.NoError(t, err)
	defer mockDockerEngine.Close()

	receiver := newMetricsReceiver(
		receivertest.NewNopSettings(metadata.Type),
		newTestConfigBuilder().
			withDefaultLabels().
			withMetrics(allMetricsEnabled).
			withAPIVersion(dockerAPIVersion).
			withStreamStats(true).
			withEndpoint(mockDockerEngine.URL).build(),
	)

	err = receiver.start(t.Context(), componenttest.NewNopHost())
	require.NoError(t, err)
	defer func() { require.NoError(t, receiver.shutdown(t.Context())) }()

	// Streaming goroutines deliver stats asynchronously; poll until the cache is populated.
	var actualMetrics pmetric.Metrics
	require.Eventually(t, func() bool {
		var scrapeErr error
		actualMetrics, scrapeErr = receiver.scrapeV2(t.Context())
		return scrapeErr == nil && actualMetrics.ResourceMetrics().Len() > 0
	}, 5*time.Second, 10*time.Millisecond, "timed out waiting for streaming container stats")

	expectedMetrics, err := golden.ReadMetrics(filepath.Join(mockFolder, "single_container", "expected_metrics.yaml"))
	require.NoError(t, err)
	assert.NoError(t, pmetrictest.CompareMetrics(expectedMetrics, actualMetrics,
		pmetrictest.IgnoreMetricDataPointsOrder(),
		pmetrictest.IgnoreResourceMetricsOrder(),
		pmetrictest.IgnoreStartTimestamp(),
		pmetrictest.IgnoreTimestamp(),
		pmetrictest.IgnoreMetricValues("container.uptime"),
	))
}

func TestScrapeV2_ContainerStateStatus_MultipleStates(t *testing.T) {
	dockerAPIVersion := defaultDockerAPIVersion
	runningContainerID := "10b703fb312b25e8368ab5a3bce3a1610d1cee5d71a94920f1a7adbc5b0cb326"

	// Mock server returning 4 containers with different states: running, paused, exited, created
	containersJSON := `[
		{
			"Id": "10b703fb312b25e8368ab5a3bce3a1610d1cee5d71a94920f1a7adbc5b0cb326",
			"Names": ["/web_running"],
			"Image": "nginx",
			"State": "running",
			"Status": "Up 5 minutes"
		},
		{
			"Id": "20b703fb312b25e8368ab5a3bce3a1610d1cee5d71a94920f1a7adbc5b0cb327",
			"Names": ["/web_paused"],
			"Image": "nginx",
			"State": "paused",
			"Status": "Up 3 minutes (Paused)"
		},
		{
			"Id": "30b703fb312b25e8368ab5a3bce3a1610d1cee5d71a94920f1a7adbc5b0cb328",
			"Names": ["/web_exited"],
			"Image": "nginx",
			"State": "exited",
			"Status": "Exited (0) 2 minutes ago"
		},
		{
			"Id": "40b703fb312b25e8368ab5a3bce3a1610d1cee5d71a94920f1a7adbc5b0cb329",
			"Names": ["/web_created"],
			"Image": "nginx",
			"State": "created",
			"Status": "Created"
		}
	]`

	containerJSON, err := os.ReadFile(filepath.Clean(filepath.Join(mockFolder, "single_container", "container.json")))
	require.NoError(t, err)

	statsJSON, err := os.ReadFile(filepath.Clean(filepath.Join(mockFolder, "single_container", "stats.json")))
	require.NoError(t, err)

	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		rw.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(req.URL.Path, "/containers/json"):
			rw.WriteHeader(http.StatusOK)
			_, _ = rw.Write([]byte(containersJSON))
		case strings.HasSuffix(req.URL.Path, "/containers/"+runningContainerID+"/json"):
			rw.WriteHeader(http.StatusOK)
			_, _ = rw.Write(containerJSON)
		case strings.HasSuffix(req.URL.Path, "/containers/"+runningContainerID+"/stats"):
			rw.WriteHeader(http.StatusOK)
			_, _ = rw.Write(statsJSON)
		default:
			rw.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	metricsCfg := metadata.DefaultMetricsConfig()
	metricsCfg.ContainerStateStatus.Enabled = true

	receiver := newMetricsReceiver(
		receivertest.NewNopSettings(metadata.Type),
		newTestConfigBuilder().
			withDefaultLabels().
			withMetrics(metricsCfg).
			withAPIVersion(dockerAPIVersion).
			withEndpoint(srv.URL).build(),
	)

	err = receiver.start(t.Context(), componenttest.NewNopHost())
	require.NoError(t, err)
	defer func() { require.NoError(t, receiver.shutdown(t.Context())) }()

	metrics, err := receiver.scrapeV2(t.Context())
	require.NoError(t, err)

	// Verify container.state.status metric
	foundStatusMetric := false
	statusCounts := make(map[string]int64)

	rmSlice := metrics.ResourceMetrics()
	for i := 0; i < rmSlice.Len(); i++ {
		rm := rmSlice.At(i)
		smSlice := rm.ScopeMetrics()
		for j := 0; j < smSlice.Len(); j++ {
			sm := smSlice.At(j)
			mSlice := sm.Metrics()
			for k := 0; k < mSlice.Len(); k++ {
				m := mSlice.At(k)
				if m.Name() == "container.state.status" {
					foundStatusMetric = true
					dps := m.Sum().DataPoints()
					for l := 0; l < dps.Len(); l++ {
						dp := dps.At(l)
						statusAttr, ok := dp.Attributes().Get("container.state.status")
						require.True(t, ok)
						statusCounts[statusAttr.Str()] = dp.IntValue()
					}
				}
			}
		}
	}

	assert.True(t, foundStatusMetric, "container.state.status metric should be found")
	assert.Len(t, statusCounts, 7, "should emit all seven container states")
	assert.Equal(t, int64(1), statusCounts["running"], "running containers count mismatch")
	assert.Equal(t, int64(1), statusCounts["paused"], "paused containers count mismatch")
	assert.Equal(t, int64(1), statusCounts["exited"], "exited containers count mismatch")
	assert.Equal(t, int64(1), statusCounts["created"], "created containers count mismatch")
	assert.Equal(t, int64(0), statusCounts["restarting"], "restarting containers count mismatch")
	assert.Equal(t, int64(0), statusCounts["removing"], "removing containers count mismatch")
	assert.Equal(t, int64(0), statusCounts["dead"], "dead containers count mismatch")
}

func TestRecordBaseMetrics(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	metricsConfig := metadata.DefaultMetricsConfig()
	metricsConfig.ContainerUptime.Enabled = true
	cfg.MetricsBuilderConfig.Metrics = metricsConfig
	r := newMetricsReceiver(receivertest.NewNopSettings(metadata.Type), cfg)
	now := time.Now()
	started := now.Add(-2 * time.Second).Format(time.RFC3339)

	t.Run("ok", func(t *testing.T) {
		err := r.recordBaseMetrics(
			pcommon.NewTimestampFromTime(now),
			&ctypes.InspectResponse{
				State: &ctypes.State{
					StartedAt: started,
				},
			},
		)
		require.NoError(t, err)
		m := r.mb.Emit().ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0)
		assert.Equal(t, "container.uptime", m.Name())
		dp := m.Gauge().DataPoints()
		assert.Equal(t, 1, dp.Len())
		assert.Equal(t, 2, int(dp.At(0).DoubleValue()))
	})

	t.Run("error", func(t *testing.T) {
		err := r.recordBaseMetrics(
			pcommon.NewTimestampFromTime(now),
			&ctypes.InspectResponse{
				State: &ctypes.State{
					StartedAt: "bad date",
				},
			},
		)
		require.Error(t, err)
	})
}

type testConfigBuilder struct {
	config *Config
}

func newTestConfigBuilder() *testConfigBuilder {
	return &testConfigBuilder{config: createDefaultConfig().(*Config)}
}

func (cb *testConfigBuilder) withEndpoint(endpoint string) *testConfigBuilder {
	cb.config.Config.Endpoint = endpoint
	return cb
}

func (cb *testConfigBuilder) withAPIVersion(v string) *testConfigBuilder {
	cb.config.Config.DockerAPIVersion = v
	return cb
}

func (cb *testConfigBuilder) withMetrics(ms metadata.MetricsConfig) *testConfigBuilder {
	cb.config.MetricsBuilderConfig.Metrics = ms
	return cb
}

func (cb *testConfigBuilder) withResourceAttributes(ras metadata.ResourceAttributesConfig) *testConfigBuilder {
	cb.config.MetricsBuilderConfig.ResourceAttributes = ras
	return cb
}

func (cb *testConfigBuilder) withStreamStats(enabled bool) *testConfigBuilder {
	cb.config.Config.StreamStats = enabled
	return cb
}

func (cb *testConfigBuilder) withDefaultLabels() *testConfigBuilder {
	cb.config.EnvVarsToMetricLabels = map[string]string{
		"ENV_VAR":   "env-var-metric-label",
		"ENV_VAR_2": "env-var-metric-label-2",
	}
	cb.config.ContainerLabelsToMetricLabels = map[string]string{
		"team":              "container-metric-label",
		"container.label.2": "container-metric-label-2",
	}
	return cb
}

func (cb *testConfigBuilder) withLabelMatchers(filters ...strmatch.Config) *testConfigBuilder {
	cb.config.ContainerLabelsToResourceAttributes = filters
	return cb
}

func (cb *testConfigBuilder) build() *Config {
	return cb.config
}

func TestContainerLabelsToMetricLabelsDeprecationWarning(t *testing.T) {
	for _, tt := range []struct {
		name     string
		labels   map[string]string
		wantLogs int
	}{
		{name: "set", labels: map[string]string{"app": "app"}, wantLogs: 1},
		{name: "unset", labels: nil, wantLogs: 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			core, logs := observer.New(zap.WarnLevel)
			set := receivertest.NewNopSettings(metadata.Type)
			set.Logger = zap.New(core)
			cfg := createDefaultConfig().(*Config)
			cfg.ContainerLabelsToMetricLabels = tt.labels

			newMetricsReceiver(set, cfg)

			assert.Equal(t, tt.wantLogs, logs.FilterMessageSnippet("container_labels_to_metric_labels").Len())
		})
	}
}
