// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package kubeletstatsreceiver

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/receiver/receivertest"
	"go.opentelemetry.io/collector/scraper"
	"go.opentelemetry.io/collector/scraper/scrapererror"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	clienttesting "k8s.io/client-go/testing"
	stats "k8s.io/kubelet/pkg/apis/stats/v1alpha1"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/common/testutil"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/k8sconfig"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/golden"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/pdatatest/pmetrictest"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/kubeletstatsreceiver/internal/kubelet"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/kubeletstatsreceiver/internal/metadata"
)

func init() {
	// Disable WatchListClient feature gate for tests as fake clientset doesn't support bookmark events
	// See: https://github.com/kubernetes/kubernetes/issues/129408
	os.Setenv("KUBE_FEATURE_WatchListClient", "false")
}

const (
	// Number of resources by type in testdata/stats-summary.json
	numContainers       = 9
	numPods             = 9
	numNodes            = 1
	numVolumes          = 8
	numSystemContainers = 3

	// Number of metrics by resource
	nodeMetrics            = 15
	podMetrics             = 15
	containerMetrics       = 11
	volumeMetrics          = 5
	systemContainerMetrics = 4

	dataLen = numContainers*containerMetrics + numPods*podMetrics + numNodes*nodeMetrics + numVolumes*volumeMetrics
)

var allMetricGroups = map[kubelet.MetricGroup]bool{
	kubelet.ContainerMetricGroup: true,
	kubelet.PodMetricGroup:       true,
	kubelet.NodeMetricGroup:      true,
	kubelet.VolumeMetricGroup:    true,
}

func TestScraper(t *testing.T) {
	options := &scraperOptions{
		metricGroupsToCollect: allMetricGroups,
	}
	r, err := newKubeletScraper(
		&fakeRestClient{advanceCPU: true},
		receivertest.NewNopSettings(metadata.Type),
		options,
		metadata.NewDefaultMetricsBuilderConfig(),
		"worker-42",
	)
	require.NoError(t, err)

	primeScrape(t, r)
	md, err := r.ScrapeMetrics(t.Context())
	require.NoError(t, err)
	require.Equal(t, dataLen, md.DataPointCount())
	expectedFile := filepath.Join("testdata", "scraper", "test_scraper_expected.yaml")

	// Uncomment to regenerate '*_expected.yaml' files
	// golden.WriteMetrics(t, expectedFile, md)

	expectedMetrics, err := golden.ReadMetrics(expectedFile)
	require.NoError(t, err)
	require.NoError(t, pmetrictest.CompareMetrics(expectedMetrics, md,
		pmetrictest.IgnoreStartTimestamp(),
		pmetrictest.IgnoreResourceMetricsOrder(),
		pmetrictest.IgnoreMetricDataPointsOrder(),
		pmetrictest.IgnoreTimestamp(),
		pmetrictest.IgnoreMetricsOrder()))
}

func TestScraperWithV1K8sConventions(t *testing.T) {
	wantMetricCounts := map[string]int{
		"container.filesystem.available": numContainers,
		"container.filesystem.capacity":  numContainers,
		"container.filesystem.usage":     numContainers,
		"container.memory.available":     numContainers,
		"container.memory.rss":           numContainers,
		"container.memory.usage":         numContainers,
		"container.memory.working_set":   numContainers,
		"k8s.node.filesystem.available":  numNodes,
		"k8s.node.filesystem.capacity":   numNodes,
		"k8s.node.filesystem.usage":      numNodes,
		"k8s.node.memory.available":      numNodes,
		"k8s.node.memory.rss":            numNodes,
		"k8s.node.memory.usage":          numNodes,
		"k8s.node.memory.working_set":    numNodes,
		"k8s.pod.filesystem.available":   numPods,
		"k8s.pod.filesystem.capacity":    numPods,
		"k8s.pod.filesystem.usage":       numPods,
		"k8s.pod.memory.available":       numPods,
		"k8s.pod.memory.rss":             numPods,
		"k8s.pod.memory.usage":           numPods,
		"k8s.pod.memory.working_set":     numPods,
	}
	tests := []struct {
		name     string
		dontEmit bool
	}{
		{name: "emit_v1"},
		{name: "emit_v1_dont_emit_v0", dontEmit: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			defer testutil.SetFeatureGateForTest(t, metadata.ReceiverKubeletStatsEmitV1K8sConventionsFeatureGate, true)()
			defer testutil.SetFeatureGateForTest(t, metadata.ReceiverKubeletStatsDontEmitV0K8sConventionsFeatureGate, tt.dontEmit)()

			r, err := newKubeletScraper(
				&fakeRestClient{advanceCPU: true},
				receivertest.NewNopSettings(metadata.Type),
				&scraperOptions{
					metricGroupsToCollect: allMetricGroups,
				},
				metadata.NewDefaultMetricsBuilderConfig(),
				"worker-42",
			)
			require.NoError(t, err)

			primeScrape(t, r)
			md, err := r.ScrapeMetrics(t.Context())
			require.NoError(t, err)
			// Legacy and v1 metrics share the same name, so only the v1 version is
			// emitted and the number of data points stays the same.
			require.Equal(t, dataLen, md.DataPointCount())

			found := map[string]int{}
			for _, rm := range md.ResourceMetrics().All() {
				for _, sm := range rm.ScopeMetrics().All() {
					for _, m := range sm.Metrics().All() {
						if _, ok := wantMetricCounts[m.Name()]; !ok {
							continue
						}
						found[m.Name()]++
						require.Equal(t, pmetric.MetricTypeSum, m.Type(), m.Name())
						require.Equal(t, "By", m.Unit(), m.Name())
						require.False(t, m.Sum().IsMonotonic(), m.Name())
						require.Equal(t, pmetric.AggregationTemporalityCumulative, m.Sum().AggregationTemporality(), m.Name())
						require.Equal(t, 1, m.Sum().DataPoints().Len(), m.Name())
					}
				}
			}
			require.Equal(t, wantMetricCounts, found)

			expectedFile := filepath.Join("testdata", "scraper", "test_scraper_with_v1_k8s_conventions_expected.yaml")

			// Uncomment to regenerate '*_expected.yaml' files
			// golden.WriteMetrics(t, expectedFile, md)

			expectedMetrics, err := golden.ReadMetrics(expectedFile)
			require.NoError(t, err)
			require.NoError(t, pmetrictest.CompareMetrics(expectedMetrics, md,
				pmetrictest.IgnoreStartTimestamp(),
				pmetrictest.IgnoreResourceMetricsOrder(),
				pmetrictest.IgnoreMetricDataPointsOrder(),
				pmetrictest.IgnoreTimestamp(),
				pmetrictest.IgnoreMetricsOrder()))
		})
	}
}

func TestScraperWithCPUUsageScrapeBased(t *testing.T) {
	options := &scraperOptions{
		metricGroupsToCollect: allMetricGroups,
	}
	r, err := newKubeletScraper(
		&fakeRestClient{},
		receivertest.NewNopSettings(metadata.Type),
		options,
		metadata.NewDefaultMetricsBuilderConfig(),
		"worker-42",
	)
	require.NoError(t, err)

	// First scrape: there is no previous CPU-time sample yet, so no *.cpu.usage metrics
	// are emitted. container.cpu.time/k8s.pod.cpu.time/k8s.node.cpu.time (the cumulative
	// counters the usage is calculated from) are unaffected and still emitted.
	md, err := r.ScrapeMetrics(t.Context())
	require.NoError(t, err)
	require.Equal(t, dataLen-numNodes-numPods-numContainers, md.DataPointCount())

	expectedFile := filepath.Join("testdata", "scraper", "test_scraper_cpu_usage_scrape_based_expected.yaml")

	// Uncomment to regenerate '*_expected.yaml' files
	// golden.WriteMetrics(t, expectedFile, md)

	expectedMetrics, err := golden.ReadMetrics(expectedFile)
	require.NoError(t, err)
	require.NoError(t, pmetrictest.CompareMetrics(expectedMetrics, md,
		pmetrictest.IgnoreStartTimestamp(),
		pmetrictest.IgnoreResourceMetricsOrder(),
		pmetrictest.IgnoreMetricDataPointsOrder(),
		pmetrictest.IgnoreTimestamp(),
		pmetrictest.IgnoreMetricsOrder()))

	// Second scrape: the fixture's kubelet CPU sample time is static, so the elapsed
	// time between the two scrapes is 0 and usage still isn't recorded. This exercises
	// the "stale/duplicate sample" guard against a real (non-synthetic) fixture.
	md2, err := r.ScrapeMetrics(t.Context())
	require.NoError(t, err)
	require.Equal(t, dataLen-numNodes-numPods-numContainers, md2.DataPointCount())
}

func TestScraperWithCPUUsageScrapeBasedSecondScrape(t *testing.T) {
	// testdata/stats-summary-second-scrape.json is a copy of testdata/stats-summary.json
	// with every resource's cpu.time advanced by 2 seconds and its cumulative
	// usageCoreNanoSeconds advanced by 2 CPU-seconds, so every *.cpu.usage metric should
	// come out to (2 CPU-seconds)/(2 seconds) = 1 core on the second scrape.
	rc := &fakeRestClient{
		statsSummaryFiles: []string{
			"testdata/stats-summary.json",
			"testdata/stats-summary-second-scrape.json",
		},
	}
	options := &scraperOptions{
		metricGroupsToCollect: allMetricGroups,
	}
	r, err := newKubeletScraper(
		rc,
		receivertest.NewNopSettings(metadata.Type),
		options,
		metadata.NewDefaultMetricsBuilderConfig(),
		"worker-42",
	)
	require.NoError(t, err)

	// First scrape: no previous CPU-time sample yet, so no *.cpu.usage metrics.
	_, err = r.ScrapeMetrics(t.Context())
	require.NoError(t, err)

	// Second scrape: a real rate can now be calculated for every resource.
	md, err := r.ScrapeMetrics(t.Context())
	require.NoError(t, err)
	require.Equal(t, dataLen, md.DataPointCount())

	expectedFile := filepath.Join("testdata", "scraper", "test_scraper_cpu_usage_scrape_based_second_scrape_expected.yaml")

	// Uncomment to regenerate '*_expected.yaml' files
	// golden.WriteMetrics(t, expectedFile, md)

	expectedMetrics, err := golden.ReadMetrics(expectedFile)
	require.NoError(t, err)
	require.NoError(t, pmetrictest.CompareMetrics(expectedMetrics, md,
		pmetrictest.IgnoreStartTimestamp(),
		pmetrictest.IgnoreResourceMetricsOrder(),
		pmetrictest.IgnoreMetricDataPointsOrder(),
		pmetrictest.IgnoreTimestamp(),
		pmetrictest.IgnoreMetricsOrder()))
}

func TestScraperWithSystemContainerMetrics(t *testing.T) {
	options := &scraperOptions{
		metricGroupsToCollect: allMetricGroups,
	}
	metricsConfig := metadata.NewDefaultMetricsBuilderConfig()
	metricsConfig.Metrics.K8sNodeSystemContainerCPUTime.Enabled = true
	metricsConfig.Metrics.K8sNodeSystemContainerCPUUsage.Enabled = true
	metricsConfig.Metrics.K8sNodeSystemContainerMemoryUsage.Enabled = true
	metricsConfig.Metrics.K8sNodeSystemContainerMemoryWorkingSet.Enabled = true

	r, err := newKubeletScraper(
		&fakeRestClient{advanceCPU: true},
		receivertest.NewNopSettings(metadata.Type),
		options,
		metricsConfig,
		"worker-42",
	)
	require.NoError(t, err)

	primeScrape(t, r)
	md, err := r.ScrapeMetrics(t.Context())
	require.NoError(t, err)

	require.Equal(t, dataLen+numSystemContainers*systemContainerMetrics, md.DataPointCount())
	expectedFile := filepath.Join("testdata", "scraper", "test_scraper_with_system_container_expected.yaml")

	// Uncomment to regenerate '*_expected.yaml' files
	// golden.WriteMetrics(t, expectedFile, md)

	expectedMetrics, err := golden.ReadMetrics(expectedFile)
	require.NoError(t, err)
	require.NoError(t, pmetrictest.CompareMetrics(expectedMetrics, md,
		pmetrictest.IgnoreStartTimestamp(),
		pmetrictest.IgnoreResourceMetricsOrder(),
		pmetrictest.IgnoreMetricDataPointsOrder(),
		pmetrictest.IgnoreTimestamp(),
		pmetrictest.IgnoreMetricsOrder()))
}

func TestScraperWithEphemeralStorageMetrics(t *testing.T) {
	options := &scraperOptions{
		metricGroupsToCollect: allMetricGroups,
	}
	metricsConfig := metadata.NewDefaultMetricsBuilderConfig()
	metricsConfig.Metrics.K8sContainerEphemeralStorageUsage.Enabled = true

	r, err := newKubeletScraper(
		&fakeRestClient{advanceCPU: true},
		receivertest.NewNopSettings(metadata.Type),
		options,
		metricsConfig,
		"worker-42",
	)
	require.NoError(t, err)

	primeScrape(t, r)
	md, err := r.ScrapeMetrics(t.Context())
	require.NoError(t, err)

	require.Equal(t, dataLen+numContainers*2, md.DataPointCount())
	expectedFile := filepath.Join("testdata", "scraper", "test_scraper_with_ephemeral_storage_expected.yaml")

	// Uncomment to regenerate '*_expected.yaml' files
	// golden.WriteMetrics(t, expectedFile, md)

	expectedMetrics, err := golden.ReadMetrics(expectedFile)
	require.NoError(t, err)
	require.NoError(t, pmetrictest.CompareMetrics(expectedMetrics, md,
		pmetrictest.IgnoreStartTimestamp(),
		pmetrictest.IgnoreResourceMetricsOrder(),
		pmetrictest.IgnoreMetricDataPointsOrder(),
		pmetrictest.IgnoreTimestamp(),
		pmetrictest.IgnoreMetricsOrder()))
}

func TestScraperWithNodeFilesystemInodeMetrics(t *testing.T) {
	options := &scraperOptions{
		metricGroupsToCollect: allMetricGroups,
	}
	metricsConfig := metadata.NewDefaultMetricsBuilderConfig()
	metricsConfig.Metrics.K8sNodeFilesystemInodeCount.Enabled = true
	metricsConfig.Metrics.K8sNodeFilesystemInodeFree.Enabled = true

	r, err := newKubeletScraper(
		&fakeRestClient{advanceCPU: true},
		receivertest.NewNopSettings(metadata.Type),
		options,
		metricsConfig,
		"worker-42",
	)
	require.NoError(t, err)

	primeScrape(t, r)
	md, err := r.ScrapeMetrics(t.Context())
	require.NoError(t, err)

	require.Equal(t, dataLen+2, md.DataPointCount())
	expectedFile := filepath.Join("testdata", "scraper", "test_scraper_with_node_filesystem_inode_expected.yaml")

	// Uncomment to regenerate '*_expected.yaml' files
	// golden.WriteMetrics(t, expectedFile, md)

	expectedMetrics, err := golden.ReadMetrics(expectedFile)
	require.NoError(t, err)
	require.NoError(t, pmetrictest.CompareMetrics(expectedMetrics, md,
		pmetrictest.IgnoreStartTimestamp(),
		pmetrictest.IgnoreResourceMetricsOrder(),
		pmetrictest.IgnoreMetricDataPointsOrder(),
		pmetrictest.IgnoreTimestamp(),
		pmetrictest.IgnoreMetricsOrder()))
}

func TestScraperWithPodFilesystemInodeMetrics(t *testing.T) {
	options := &scraperOptions{
		metricGroupsToCollect: allMetricGroups,
	}
	metricsConfig := metadata.NewDefaultMetricsBuilderConfig()
	metricsConfig.Metrics.K8sPodFilesystemInodeUsed.Enabled = true

	r, err := newKubeletScraper(
		&fakeRestClient{advanceCPU: true},
		receivertest.NewNopSettings(metadata.Type),
		options,
		metricsConfig,
		"worker-42",
	)
	require.NoError(t, err)

	primeScrape(t, r)
	md, err := r.ScrapeMetrics(t.Context())
	require.NoError(t, err)

	require.Equal(t, dataLen+numPods, md.DataPointCount())
	expectedFile := filepath.Join("testdata", "scraper", "test_scraper_with_pod_filesystem_inode_expected.yaml")

	// Uncomment to regenerate '*_expected.yaml' files
	// golden.WriteMetrics(t, expectedFile, md)

	expectedMetrics, err := golden.ReadMetrics(expectedFile)
	require.NoError(t, err)
	require.NoError(t, pmetrictest.CompareMetrics(expectedMetrics, md,
		pmetrictest.IgnoreStartTimestamp(),
		pmetrictest.IgnoreResourceMetricsOrder(),
		pmetrictest.IgnoreMetricDataPointsOrder(),
		pmetrictest.IgnoreTimestamp(),
		pmetrictest.IgnoreMetricsOrder()))
}

func TestScraperWithRlimitMetrics(t *testing.T) {
	options := &scraperOptions{
		metricGroupsToCollect: allMetricGroups,
	}
	metricsConfig := metadata.NewDefaultMetricsBuilderConfig()
	metricsConfig.Metrics.K8sNodePidUsage.Enabled = true
	metricsConfig.Metrics.K8sNodePidLimit.Enabled = true

	r, err := newKubeletScraper(
		&fakeRestClient{advanceCPU: true},
		receivertest.NewNopSettings(metadata.Type),
		options,
		metricsConfig,
		"worker-42",
	)
	require.NoError(t, err)

	primeScrape(t, r)
	md, err := r.ScrapeMetrics(t.Context())
	require.NoError(t, err)

	require.Equal(t, dataLen+2, md.DataPointCount())
	expectedFile := filepath.Join("testdata", "scraper", "test_scraper_with_rlimit_expected.yaml")

	// Uncomment to regenerate '*_expected.yaml' files
	// golden.WriteMetrics(t, expectedFile, md)

	expectedMetrics, err := golden.ReadMetrics(expectedFile)
	require.NoError(t, err)
	require.NoError(t, pmetrictest.CompareMetrics(expectedMetrics, md,
		pmetrictest.IgnoreStartTimestamp(),
		pmetrictest.IgnoreResourceMetricsOrder(),
		pmetrictest.IgnoreMetricDataPointsOrder(),
		pmetrictest.IgnoreTimestamp(),
		pmetrictest.IgnoreMetricsOrder()))
}

func TestScraperWithInterfacesMetrics(t *testing.T) {
	options := &scraperOptions{
		metricGroupsToCollect: allMetricGroups,
		allNetworkInterfaces: map[kubelet.MetricGroup]bool{
			kubelet.NodeMetricGroup: true,
			kubelet.PodMetricGroup:  true,
		},
	}
	r, err := newKubeletScraper(
		&fakeRestClient{advanceCPU: true},
		receivertest.NewNopSettings(metadata.Type),
		options,
		metadata.NewDefaultMetricsBuilderConfig(),
		"worker-42",
	)
	require.NoError(t, err)

	primeScrape(t, r)
	md, err := r.ScrapeMetrics(t.Context())
	require.NoError(t, err)

	require.Equal(t, dataLen+numPods*4+numNodes*4, md.DataPointCount())
	expectedFile := filepath.Join("testdata", "scraper", "test_scraper_with_interfaces_metrics.yaml")

	// Uncomment to regenerate '*_expected.yaml' files
	// golden.WriteMetrics(t, expectedFile, md)

	expectedMetrics, err := golden.ReadMetrics(expectedFile)
	require.NoError(t, err)
	require.NoError(t, pmetrictest.CompareMetrics(expectedMetrics, md,
		pmetrictest.IgnoreStartTimestamp(),
		pmetrictest.IgnoreResourceMetricsOrder(),
		pmetrictest.IgnoreMetricDataPointsOrder(),
		pmetrictest.IgnoreTimestamp(),
		pmetrictest.IgnoreMetricsOrder()))
}

func TestScraperWithCPUNodeUtilization(t *testing.T) {
	watcherStarted := make(chan struct{})
	// Create the fake client.
	client := fake.NewClientset()
	// A catch-all watch reactor that allows us to inject the watcherStarted channel.
	client.PrependWatchReactor("*", func(action clienttesting.Action) (handled bool, ret watch.Interface, err error) {
		gvr := action.GetResource()
		ns := action.GetNamespace()
		watch, err := client.Tracker().Watch(gvr, ns)
		if err != nil {
			return false, nil, err
		}
		close(watcherStarted)
		return true, watch, nil
	})

	options := &scraperOptions{
		metricGroupsToCollect: map[kubelet.MetricGroup]bool{
			kubelet.ContainerMetricGroup: true,
			kubelet.PodMetricGroup:       true,
		},
		k8sAPIClient: client,
	}
	r, err := newKubeletScraper(
		&fakeRestClient{advanceCPU: true},
		receivertest.NewNopSettings(metadata.Type),
		options,
		metadata.MetricsBuilderConfig{
			Metrics: metadata.MetricsConfig{
				K8sContainerCPUNodeUtilization: metadata.K8sContainerCPUNodeUtilizationMetricConfig{
					Enabled: true,
				},
				K8sPodCPUNodeUtilization: metadata.K8sPodCPUNodeUtilizationMetricConfig{
					Enabled: true,
				},
			},
			ResourceAttributes: metadata.DefaultResourceAttributesConfig(),
		},
		"worker-42",
	)
	require.NoError(t, err)

	err = r.Start(t.Context(), componenttest.NewNopHost())
	require.NoError(t, err)

	// we wait until the watcher starts
	<-watcherStarted
	// Inject an event node into the fake client.
	node := getNodeWithCPUCapacity("worker-42", 8)
	_, err = client.CoreV1().Nodes().Create(t.Context(), node, metav1.CreateOptions{})
	if err != nil {
		require.NoError(t, err)
	}

	var md pmetric.Metrics
	require.Eventually(t, func() bool {
		md, err = r.ScrapeMetrics(t.Context())
		require.NoError(t, err)
		return numContainers+numPods == md.DataPointCount()
	}, 10*time.Second, 100*time.Millisecond,
		"metrics not collected")

	expectedFile := filepath.Join("testdata", "scraper", "test_scraper_cpu_util_nodelimit_expected.yaml")

	// Uncomment to regenerate '*_expected.yaml' files
	// golden.WriteMetrics(t, expectedFile, md)

	expectedMetrics, err := golden.ReadMetrics(expectedFile)
	require.NoError(t, err)
	require.NoError(t, pmetrictest.CompareMetrics(expectedMetrics, md,
		pmetrictest.IgnoreStartTimestamp(),
		pmetrictest.IgnoreResourceMetricsOrder(),
		pmetrictest.IgnoreMetricDataPointsOrder(),
		pmetrictest.IgnoreTimestamp(),
		pmetrictest.IgnoreMetricsOrder()))

	err = r.Shutdown(t.Context())
	require.NoError(t, err)
}

func TestScraperWithMemoryNodeUtilization(t *testing.T) {
	watcherStarted := make(chan struct{})
	// Create the fake client.
	client := fake.NewClientset()
	// A catch-all watch reactor that allows us to inject the watcherStarted channel.
	client.PrependWatchReactor("*", func(action clienttesting.Action) (handled bool, ret watch.Interface, err error) {
		gvr := action.GetResource()
		ns := action.GetNamespace()
		watch, err := client.Tracker().Watch(gvr, ns)
		if err != nil {
			return false, nil, err
		}
		close(watcherStarted)
		return true, watch, nil
	})

	options := &scraperOptions{
		metricGroupsToCollect: map[kubelet.MetricGroup]bool{
			kubelet.ContainerMetricGroup: true,
			kubelet.PodMetricGroup:       true,
		},
		k8sAPIClient: client,
	}
	r, err := newKubeletScraper(
		&fakeRestClient{},
		receivertest.NewNopSettings(metadata.Type),
		options,
		metadata.MetricsBuilderConfig{
			Metrics: metadata.MetricsConfig{
				K8sContainerMemoryNodeUtilization: metadata.K8sContainerMemoryNodeUtilizationMetricConfig{
					Enabled: true,
				}, K8sPodMemoryNodeUtilization: metadata.K8sPodMemoryNodeUtilizationMetricConfig{
					Enabled: true,
				},
			},
			ResourceAttributes: metadata.DefaultResourceAttributesConfig(),
		},
		"worker-42",
	)
	require.NoError(t, err)

	err = r.Start(t.Context(), componenttest.NewNopHost())
	require.NoError(t, err)

	// we wait until the watcher starts
	<-watcherStarted
	// Inject an event node into the fake client.
	node := getNodeWithMemoryCapacity("worker-42", "32564740Ki")
	_, err = client.CoreV1().Nodes().Create(t.Context(), node, metav1.CreateOptions{})
	if err != nil {
		require.NoError(t, err)
	}

	var md pmetric.Metrics
	require.Eventually(t, func() bool {
		md, err = r.ScrapeMetrics(t.Context())
		require.NoError(t, err)
		return numContainers+numPods == md.DataPointCount()
	}, 10*time.Second, 100*time.Millisecond,
		"metrics not collected")
	expectedFile := filepath.Join("testdata", "scraper", "test_scraper_memory_util_nodelimit_expected.yaml")

	// Uncomment to regenerate '*_expected.yaml' files
	// golden.WriteMetrics(t, expectedFile, md)

	expectedMetrics, err := golden.ReadMetrics(expectedFile)
	require.NoError(t, err)
	require.NoError(t, pmetrictest.CompareMetrics(expectedMetrics, md,
		pmetrictest.IgnoreStartTimestamp(),
		pmetrictest.IgnoreResourceMetricsOrder(),
		pmetrictest.IgnoreMetricDataPointsOrder(),
		pmetrictest.IgnoreTimestamp(),
		pmetrictest.IgnoreMetricsOrder()))

	err = r.Shutdown(t.Context())
	require.NoError(t, err)
}

func TestScraperWithMetadata(t *testing.T) {
	tests := []struct {
		name           string
		metadataLabels []kubelet.MetadataLabel
		metricGroups   map[kubelet.MetricGroup]bool
		dataLen        int
		metricPrefix   string
		requiredLabel  string
	}{
		{
			name:           "Container_Metadata",
			metadataLabels: []kubelet.MetadataLabel{kubelet.MetadataLabelContainerID},
			metricGroups: map[kubelet.MetricGroup]bool{
				kubelet.ContainerMetricGroup: true,
			},
			dataLen:       numContainers * containerMetrics,
			metricPrefix:  "container.",
			requiredLabel: "container.id",
		},
		{
			name:           "Volume_Metadata",
			metadataLabels: []kubelet.MetadataLabel{kubelet.MetadataLabelVolumeType},
			metricGroups: map[kubelet.MetricGroup]bool{
				kubelet.VolumeMetricGroup: true,
			},
			dataLen:       numVolumes * volumeMetrics,
			metricPrefix:  "k8s.volume.",
			requiredLabel: "k8s.volume.type",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			options := &scraperOptions{
				extraMetadataLabels:   tt.metadataLabels,
				metricGroupsToCollect: tt.metricGroups,
			}
			r, err := newKubeletScraper(
				&fakeRestClient{advanceCPU: true},
				receivertest.NewNopSettings(metadata.Type),
				options,
				metadata.NewDefaultMetricsBuilderConfig(),
				"worker-42",
			)
			require.NoError(t, err)

			primeScrape(t, r)
			md, err := r.ScrapeMetrics(t.Context())
			require.NoError(t, err)

			filename := "test_scraper_with_metadata_" + tt.name + "_expected.yaml"
			expectedFile := filepath.Join("testdata", "scraper", filename)

			// Uncomment to regenerate '*_expected.yaml' files
			// golden.WriteMetrics(t, expectedFile, md)

			expectedMetrics, err := golden.ReadMetrics(expectedFile)
			require.NoError(t, err)
			require.NoError(t, pmetrictest.CompareMetrics(expectedMetrics, md,
				pmetrictest.IgnoreStartTimestamp(),
				pmetrictest.IgnoreResourceMetricsOrder(),
				pmetrictest.IgnoreMetricDataPointsOrder(),
				pmetrictest.IgnoreTimestamp(),
				pmetrictest.IgnoreMetricsOrder()))
		})
	}
}

func TestScraperWithPercentMetrics(t *testing.T) {
	options := &scraperOptions{
		metricGroupsToCollect: map[kubelet.MetricGroup]bool{
			kubelet.ContainerMetricGroup: true,
			kubelet.PodMetricGroup:       true,
		},
	}
	metricsConfig := metadata.MetricsBuilderConfig{
		Metrics: metadata.MetricsConfig{
			ContainerCPUTime: metadata.ContainerCPUTimeMetricConfig{
				Enabled: false,
			},
			ContainerFilesystemAvailable: metadata.ContainerFilesystemAvailableMetricConfig{
				Enabled: false,
			},
			ContainerFilesystemCapacity: metadata.ContainerFilesystemCapacityMetricConfig{
				Enabled: false,
			},
			ContainerFilesystemUsage: metadata.ContainerFilesystemUsageMetricConfig{
				Enabled: false,
			},
			ContainerMemoryAvailable: metadata.ContainerMemoryAvailableMetricConfig{
				Enabled: false,
			},
			ContainerMemoryMajorPageFaults: metadata.ContainerMemoryMajorPageFaultsMetricConfig{
				Enabled: false,
			},
			ContainerMemoryPageFaults: metadata.ContainerMemoryPageFaultsMetricConfig{
				Enabled: false,
			},
			ContainerMemoryRss: metadata.ContainerMemoryRssMetricConfig{
				Enabled: false,
			},
			ContainerMemoryUsage: metadata.ContainerMemoryUsageMetricConfig{
				Enabled: false,
			},
			K8sContainerCPULimitUtilization: metadata.K8sContainerCPULimitUtilizationMetricConfig{
				Enabled: true,
			},
			K8sContainerCPURequestUtilization: metadata.K8sContainerCPURequestUtilizationMetricConfig{
				Enabled: true,
			},
			K8sContainerMemoryLimitUtilization: metadata.K8sContainerMemoryLimitUtilizationMetricConfig{
				Enabled: true,
			},
			K8sContainerMemoryRequestUtilization: metadata.K8sContainerMemoryRequestUtilizationMetricConfig{
				Enabled: true,
			},
			ContainerMemoryWorkingSet: metadata.ContainerMemoryWorkingSetMetricConfig{
				Enabled: false,
			},
			K8sNodeCPUTime: metadata.K8sNodeCPUTimeMetricConfig{
				Enabled: false,
			},
			K8sNodeFilesystemAvailable: metadata.K8sNodeFilesystemAvailableMetricConfig{
				Enabled: false,
			},
			K8sNodeFilesystemCapacity: metadata.K8sNodeFilesystemCapacityMetricConfig{
				Enabled: false,
			},
			K8sNodeFilesystemUsage: metadata.K8sNodeFilesystemUsageMetricConfig{
				Enabled: false,
			},
			K8sNodeMemoryAvailable: metadata.K8sNodeMemoryAvailableMetricConfig{
				Enabled: false,
			},
			K8sNodeMemoryMajorPageFaults: metadata.K8sNodeMemoryMajorPageFaultsMetricConfig{
				Enabled: false,
			},
			K8sNodeMemoryPageFaults: metadata.K8sNodeMemoryPageFaultsMetricConfig{
				Enabled: false,
			},
			K8sNodeMemoryRss: metadata.K8sNodeMemoryRssMetricConfig{
				Enabled: false,
			},
			K8sNodeMemoryUsage: metadata.K8sNodeMemoryUsageMetricConfig{
				Enabled: false,
			},
			K8sNodeMemoryWorkingSet: metadata.K8sNodeMemoryWorkingSetMetricConfig{
				Enabled: false,
			},
			K8sNodeNetworkErrors: metadata.K8sNodeNetworkErrorsMetricConfig{
				Enabled: false,
			},
			K8sNodeNetworkIo: metadata.K8sNodeNetworkIoMetricConfig{
				Enabled: false,
			},
			K8sPodCPUTime: metadata.K8sPodCPUTimeMetricConfig{
				Enabled: false,
			},
			K8sPodFilesystemAvailable: metadata.K8sPodFilesystemAvailableMetricConfig{
				Enabled: false,
			},
			K8sPodFilesystemCapacity: metadata.K8sPodFilesystemCapacityMetricConfig{
				Enabled: false,
			},
			K8sPodFilesystemUsage: metadata.K8sPodFilesystemUsageMetricConfig{
				Enabled: false,
			},
			K8sPodMemoryAvailable: metadata.K8sPodMemoryAvailableMetricConfig{
				Enabled: false,
			},
			K8sPodMemoryMajorPageFaults: metadata.K8sPodMemoryMajorPageFaultsMetricConfig{
				Enabled: false,
			},
			K8sPodMemoryPageFaults: metadata.K8sPodMemoryPageFaultsMetricConfig{
				Enabled: false,
			},
			K8sPodMemoryRss: metadata.K8sPodMemoryRssMetricConfig{
				Enabled: false,
			},
			K8sPodMemoryUsage: metadata.K8sPodMemoryUsageMetricConfig{
				Enabled: false,
			},
			K8sPodCPULimitUtilization: metadata.K8sPodCPULimitUtilizationMetricConfig{
				Enabled: true,
			},
			K8sPodCPURequestUtilization: metadata.K8sPodCPURequestUtilizationMetricConfig{
				Enabled: true,
			},
			K8sPodMemoryLimitUtilization: metadata.K8sPodMemoryLimitUtilizationMetricConfig{
				Enabled: true,
			},
			K8sPodMemoryRequestUtilization: metadata.K8sPodMemoryRequestUtilizationMetricConfig{
				Enabled: true,
			},
			K8sPodMemoryWorkingSet: metadata.K8sPodMemoryWorkingSetMetricConfig{
				Enabled: false,
			},
			K8sPodNetworkErrors: metadata.K8sPodNetworkErrorsMetricConfig{
				Enabled: false,
			},
			K8sPodNetworkIo: metadata.K8sPodNetworkIoMetricConfig{
				Enabled: false,
			},
			K8sVolumeAvailable: metadata.K8sVolumeAvailableMetricConfig{
				Enabled: false,
			},
			K8sVolumeCapacity: metadata.K8sVolumeCapacityMetricConfig{
				Enabled: false,
			},
			K8sPodVolumeUsage: metadata.K8sPodVolumeUsageMetricConfig{
				Enabled: false,
			},
			K8sVolumeInodes: metadata.K8sVolumeInodesMetricConfig{
				Enabled: false,
			},
			K8sVolumeInodesFree: metadata.K8sVolumeInodesFreeMetricConfig{
				Enabled: false,
			},
			K8sVolumeInodesUsed: metadata.K8sVolumeInodesUsedMetricConfig{
				Enabled: false,
			},
		},
		ResourceAttributes: metadata.DefaultResourceAttributesConfig(),
	}
	r, err := newKubeletScraper(
		&fakeRestClient{advanceCPU: true},
		receivertest.NewNopSettings(metadata.Type),
		options,
		metricsConfig,
		"worker-42",
	)
	require.NoError(t, err)

	primeScrape(t, r)
	md, err := r.ScrapeMetrics(t.Context())
	require.NoError(t, err)

	expectedFile := filepath.Join("testdata", "scraper", "test_scraper_with_percent_expected.yaml")

	// Uncomment to regenerate '*_expected.yaml' files
	// golden.WriteMetrics(t, expectedFile, md)

	expectedMetrics, err := golden.ReadMetrics(expectedFile)
	require.NoError(t, err)
	require.NoError(t, pmetrictest.CompareMetrics(expectedMetrics, md,
		pmetrictest.IgnoreStartTimestamp(),
		pmetrictest.IgnoreMetricDataPointsOrder(),
		pmetrictest.IgnoreTimestamp(),
		pmetrictest.IgnoreMetricsOrder()))
}

func TestScraperWithPercentMetricsSemconvFeatureGates(t *testing.T) {
	tests := []struct {
		name          string
		emitV1        bool
		dontEmitV0    bool
		v1Config      bool
		podsFail      bool
		expectedFile  string
		expectedNames []string
	}{
		{
			name:         "legacy_only",
			expectedFile: "test_scraper_with_percent_semconv_legacy_only_expected.yaml",
			expectedNames: []string{
				"k8s.container.cpu_limit_utilization",
				"k8s.container.cpu_request_utilization",
				"k8s.container.memory_limit_utilization",
				"k8s.container.memory_request_utilization",
				"k8s.pod.cpu_limit_utilization",
				"k8s.pod.cpu_request_utilization",
				"k8s.pod.memory_limit_utilization",
				"k8s.pod.memory_request_utilization",
			},
		},
		{
			// EmitV1K8sConventions alone: the legacy metrics keep being emitted
			// next to the new ones, since their names differ.
			name:         "legacy_and_v1",
			emitV1:       true,
			expectedFile: "test_scraper_with_percent_semconv_legacy_and_v1_expected.yaml",
			expectedNames: []string{
				"k8s.container.cpu_limit_utilization",
				"k8s.container.cpu_request_utilization",
				"k8s.container.memory_limit_utilization",
				"k8s.container.memory_request_utilization",
				"k8s.pod.cpu_limit_utilization",
				"k8s.pod.cpu_request_utilization",
				"k8s.pod.memory_limit_utilization",
				"k8s.pod.memory_request_utilization",
				"k8s.container.cpu.limit.utilization",
				"k8s.container.cpu.request.utilization",
				"k8s.container.memory.limit.utilization",
				"k8s.container.memory.request.utilization",
				"k8s.pod.cpu.limit.utilization",
				"k8s.pod.cpu.request.utilization",
				"k8s.pod.memory.limit.utilization",
				"k8s.pod.memory.request.utilization",
			},
		},
		{
			name:         "v1_only",
			emitV1:       true,
			dontEmitV0:   true,
			expectedFile: "test_scraper_with_percent_semconv_v1_only_expected.yaml",
			expectedNames: []string{
				"k8s.container.cpu.limit.utilization",
				"k8s.container.cpu.request.utilization",
				"k8s.container.memory.limit.utilization",
				"k8s.container.memory.request.utilization",
				"k8s.pod.cpu.limit.utilization",
				"k8s.pod.cpu.request.utilization",
				"k8s.pod.memory.limit.utilization",
				"k8s.pod.memory.request.utilization",
			},
		},
		{
			// DontEmitV0K8sConventions alone: the legacy metrics are dropped and
			// the new ones are not emitted yet, so nothing is emitted.
			name:       "dont_emit_v0_only",
			dontEmitV0: true,
		},
		{
			// Only the v1 metrics are configured: they are emitted on their own
			// and still trigger the /pods requests they need.
			name:         "v1_config_only",
			emitV1:       true,
			v1Config:     true,
			expectedFile: "test_scraper_with_percent_semconv_v1_only_expected.yaml",
			expectedNames: []string{
				"k8s.container.cpu.limit.utilization",
				"k8s.container.cpu.request.utilization",
				"k8s.container.memory.limit.utilization",
				"k8s.container.memory.request.utilization",
				"k8s.pod.cpu.limit.utilization",
				"k8s.pod.cpu.request.utilization",
				"k8s.pod.memory.limit.utilization",
				"k8s.pod.memory.request.utilization",
			},
		},
		{
			// Only the v1 metrics are configured, without EmitV1K8sConventions:
			// they are disabled, so /pods must not be requested (it fails here).
			name:     "v1_config_without_emit_v1",
			v1Config: true,
			podsFail: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			defer testutil.SetFeatureGateForTest(t, metadata.ReceiverKubeletStatsEmitV1K8sConventionsFeatureGate, tt.emitV1)()
			defer testutil.SetFeatureGateForTest(t, metadata.ReceiverKubeletStatsDontEmitV0K8sConventionsFeatureGate, tt.dontEmitV0)()

			metricsConfig := metadata.NewDefaultMetricsBuilderConfig()
			if tt.v1Config {
				metricsConfig.Metrics.K8sContainerCPULimitUtilizationV1.Enabled = true
				metricsConfig.Metrics.K8sContainerCPURequestUtilizationV1.Enabled = true
				metricsConfig.Metrics.K8sContainerMemoryLimitUtilizationV1.Enabled = true
				metricsConfig.Metrics.K8sContainerMemoryRequestUtilizationV1.Enabled = true
				metricsConfig.Metrics.K8sPodCPULimitUtilizationV1.Enabled = true
				metricsConfig.Metrics.K8sPodCPURequestUtilizationV1.Enabled = true
				metricsConfig.Metrics.K8sPodMemoryLimitUtilizationV1.Enabled = true
				metricsConfig.Metrics.K8sPodMemoryRequestUtilizationV1.Enabled = true
			} else {
				// The v1 metrics are enabled from the legacy config when
				// EmitV1K8sConventions is enabled.
				metricsConfig.Metrics.K8sContainerCPULimitUtilization.Enabled = true
				metricsConfig.Metrics.K8sContainerCPURequestUtilization.Enabled = true
				metricsConfig.Metrics.K8sContainerMemoryLimitUtilization.Enabled = true
				metricsConfig.Metrics.K8sContainerMemoryRequestUtilization.Enabled = true
				metricsConfig.Metrics.K8sPodCPULimitUtilization.Enabled = true
				metricsConfig.Metrics.K8sPodCPURequestUtilization.Enabled = true
				metricsConfig.Metrics.K8sPodMemoryLimitUtilization.Enabled = true
				metricsConfig.Metrics.K8sPodMemoryRequestUtilization.Enabled = true
			}

			r, err := newKubeletScraper(
				&fakeRestClient{advanceCPU: true, podsFail: tt.podsFail},
				receivertest.NewNopSettings(metadata.Type),
				&scraperOptions{
					metricGroupsToCollect: map[kubelet.MetricGroup]bool{
						kubelet.ContainerMetricGroup: true,
						kubelet.PodMetricGroup:       true,
					},
				},
				metricsConfig,
				"worker-42",
			)
			require.NoError(t, err)

			primeScrape(t, r)
			md, err := r.ScrapeMetrics(t.Context())
			require.NoError(t, err)

			keepUtilizationMetrics(md)
			require.ElementsMatch(t, tt.expectedNames, metricNames(md))
			if tt.expectedFile == "" {
				require.Zero(t, md.MetricCount())
				return
			}

			expectedFile := filepath.Join("testdata", "scraper", tt.expectedFile)

			// Uncomment to regenerate '*_expected.yaml' files
			// golden.WriteMetrics(t, expectedFile, md)

			expectedMetrics, err := golden.ReadMetrics(expectedFile)
			require.NoError(t, err)
			require.NoError(t, pmetrictest.CompareMetrics(expectedMetrics, md,
				pmetrictest.IgnoreStartTimestamp(),
				pmetrictest.IgnoreMetricDataPointsOrder(),
				pmetrictest.IgnoreTimestamp(),
				pmetrictest.IgnoreMetricsOrder()))
		})
	}
}

// keepUtilizationMetrics drops every metric that is not a pod or container
// {cpu,memory} {limit,request} utilization metric, along with the scopes and resources
// left empty.
func keepUtilizationMetrics(md pmetric.Metrics) {
	keep := func(name string) bool {
		if !strings.HasPrefix(name, "k8s.pod.") && !strings.HasPrefix(name, "k8s.container.") {
			return false
		}
		return strings.HasSuffix(name, "_limit_utilization") ||
			strings.HasSuffix(name, "_request_utilization") ||
			strings.HasSuffix(name, ".limit.utilization") ||
			strings.HasSuffix(name, ".request.utilization")
	}
	md.ResourceMetrics().RemoveIf(func(rm pmetric.ResourceMetrics) bool {
		rm.ScopeMetrics().RemoveIf(func(sm pmetric.ScopeMetrics) bool {
			sm.Metrics().RemoveIf(func(m pmetric.Metric) bool {
				return !keep(m.Name())
			})
			return sm.Metrics().Len() == 0
		})
		return rm.ScopeMetrics().Len() == 0
	})
}

// metricNames returns the distinct metric names present in md.
func metricNames(md pmetric.Metrics) []string {
	seen := map[string]struct{}{}
	var names []string
	for _, rm := range md.ResourceMetrics().All() {
		for _, sm := range rm.ScopeMetrics().All() {
			for _, m := range sm.Metrics().All() {
				if _, ok := seen[m.Name()]; !ok {
					seen[m.Name()] = struct{}{}
					names = append(names, m.Name())
				}
			}
		}
	}
	return names
}

func TestScraperWithMetricGroups(t *testing.T) {
	tests := []struct {
		name         string
		metricGroups map[kubelet.MetricGroup]bool
		dataLen      int
	}{
		{
			name:         "all_groups",
			metricGroups: allMetricGroups,
			dataLen:      dataLen,
		},
		{
			name: "only_container_group",
			metricGroups: map[kubelet.MetricGroup]bool{
				kubelet.ContainerMetricGroup: true,
			},
			dataLen: numContainers * containerMetrics,
		},
		{
			name: "only_pod_group",
			metricGroups: map[kubelet.MetricGroup]bool{
				kubelet.PodMetricGroup: true,
			},
			dataLen: numPods * podMetrics,
		},
		{
			name: "only_node_group",
			metricGroups: map[kubelet.MetricGroup]bool{
				kubelet.NodeMetricGroup: true,
			},
			dataLen: numNodes * nodeMetrics,
		},
		{
			name: "only_volume_group",
			metricGroups: map[kubelet.MetricGroup]bool{
				kubelet.VolumeMetricGroup: true,
			},
			dataLen: numVolumes * volumeMetrics,
		},
		{
			name: "pod_and_node_groups",
			metricGroups: map[kubelet.MetricGroup]bool{
				kubelet.PodMetricGroup:  true,
				kubelet.NodeMetricGroup: true,
			},
			dataLen: numNodes*nodeMetrics + numPods*podMetrics,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			r, err := newKubeletScraper(
				&fakeRestClient{advanceCPU: true},
				receivertest.NewNopSettings(metadata.Type),
				&scraperOptions{
					extraMetadataLabels:   []kubelet.MetadataLabel{kubelet.MetadataLabelContainerID},
					metricGroupsToCollect: test.metricGroups,
				},
				metadata.NewDefaultMetricsBuilderConfig(),
				"worker-42",
			)
			require.NoError(t, err)

			primeScrape(t, r)
			md, err := r.ScrapeMetrics(t.Context())
			require.NoError(t, err)

			filename := "test_scraper_with_metric_groups_" + test.name + "_expected.yaml"
			expectedFile := filepath.Join("testdata", "scraper", filename)

			// Uncomment to regenerate '*_expected.yaml' files
			// golden.WriteMetrics(t, expectedFile, md)

			expectedMetrics, err := golden.ReadMetrics(expectedFile)
			require.NoError(t, err)
			require.NoError(t, pmetrictest.CompareMetrics(expectedMetrics, md,
				pmetrictest.IgnoreStartTimestamp(),
				pmetrictest.IgnoreResourceMetricsOrder(),
				pmetrictest.IgnoreMetricDataPointsOrder(),
				pmetrictest.IgnoreTimestamp(),
				pmetrictest.IgnoreMetricsOrder()))
		})
	}
}

type expectedVolume struct {
	name   string
	typ    string
	labels map[string]string
}

func TestScraperWithPVCDetailedLabels(t *testing.T) {
	tests := []struct {
		name               string
		k8sAPIClient       kubernetes.Interface
		expectedVolumes    map[string]expectedVolume
		volumeClaimsToMiss map[string]bool
		dataLen            int
		numLogs            int
	}{
		{
			name:         "successful",
			k8sAPIClient: fake.NewClientset(getValidMockedObjects()...),
			expectedVolumes: map[string]expectedVolume{
				"volume_claim_1": {
					name:   "storage-provisioner-token-qzlx6",
					typ:    "awsElasticBlockStore",
					labels: map[string]string{},
				},
				"volume_claim_2": {
					name:   "kube-proxy",
					typ:    "gcePersistentDisk",
					labels: map[string]string{},
				},
				"volume_claim_3": {
					name:   "coredns-token-dzc5t",
					typ:    "glusterfs",
					labels: map[string]string{},
				},
			},
			dataLen: numVolumes,
		},
		{
			name:         "nonexistent_pvc",
			k8sAPIClient: fake.NewClientset(),
			dataLen:      numVolumes - 3,
			volumeClaimsToMiss: map[string]bool{
				"volume_claim_1": true,
				"volume_claim_2": true,
				"volume_claim_3": true,
			},
			numLogs: 3,
		},
		{
			name:         "empty_volume_name_in_pvc",
			k8sAPIClient: fake.NewClientset(getMockedObjectsWithEmptyVolumeName()...),
			expectedVolumes: map[string]expectedVolume{
				"volume_claim_1": {
					name:   "storage-provisioner-token-qzlx6",
					typ:    "awsElasticBlockStore",
					labels: map[string]string{},
				},
				"volume_claim_2": {
					name:   "kube-proxy",
					typ:    "gcePersistentDisk",
					labels: map[string]string{},
				},
			},
			// Two of mocked volumes are invalid and do not match any of volumes in
			// testdata/pods.json. Hence, don't expected to see metrics from them.
			dataLen: numVolumes - 1,
			volumeClaimsToMiss: map[string]bool{
				"volume_claim_3": true,
			},
			numLogs: 1,
		},
		{
			name:         "non_existent_volume_in_pvc",
			k8sAPIClient: fake.NewClientset(getMockedObjectsWithNonExistentVolumeName()...),
			expectedVolumes: map[string]expectedVolume{
				"volume_claim_1": {
					name:   "storage-provisioner-token-qzlx6",
					typ:    "awsElasticBlockStore",
					labels: map[string]string{},
				},
				"volume_claim_2": {
					name:   "kube-proxy",
					typ:    "gcePersistentDisk",
					labels: map[string]string{},
				},
			},
			// Two of mocked volumes are invalid and do not match any of volumes in
			// testdata/pods.json. Hence, don't expected to see metrics from them.
			dataLen: numVolumes - 1,
			volumeClaimsToMiss: map[string]bool{
				"volume_claim_3": true,
			},
			numLogs: 1,
		},
		{
			name:    "do_not_collect_detailed_labels",
			dataLen: numVolumes,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			mbc := metadata.NewDefaultMetricsBuilderConfig()

			r, err := newKubeletScraper(
				&fakeRestClient{},
				receivertest.NewNopSettings(metadata.Type),
				&scraperOptions{
					extraMetadataLabels: []kubelet.MetadataLabel{kubelet.MetadataLabelVolumeType},
					metricGroupsToCollect: map[kubelet.MetricGroup]bool{
						kubelet.VolumeMetricGroup: true,
					},
					k8sAPIClient: test.k8sAPIClient,
				},
				mbc,
				"worker-42",
			)
			require.NoError(t, err)

			md, err := r.ScrapeMetrics(t.Context())
			require.NoError(t, err)

			filename := "test_scraper_with_pvc_labels_" + test.name + "_expected.yaml"
			expectedFile := filepath.Join("testdata", "scraper", filename)

			// Uncomment to regenerate '*_expected.yaml' files
			// golden.WriteMetrics(t, expectedFile, md)

			expectedMetrics, err := golden.ReadMetrics(expectedFile)
			require.NoError(t, err)
			require.NoError(t, pmetrictest.CompareMetrics(expectedMetrics, md,
				pmetrictest.IgnoreStartTimestamp(),
				pmetrictest.IgnoreResourceMetricsOrder(),
				pmetrictest.IgnoreMetricDataPointsOrder(),
				pmetrictest.IgnoreTimestamp(),
				pmetrictest.IgnoreMetricsOrder()))
		})
	}
}

func TestClientErrors(t *testing.T) {
	tests := []struct {
		name                  string
		statsSummaryFail      bool
		podsFail              bool
		extraMetadataLabels   []kubelet.MetadataLabel
		metricGroupsToCollect map[kubelet.MetricGroup]bool
		expectedErr           string
		partialErr            bool
	}{
		{
			name:                  "no_errors_without_metadata",
			statsSummaryFail:      false,
			podsFail:              false,
			extraMetadataLabels:   nil,
			metricGroupsToCollect: allMetricGroups,
		},
		{
			name:                  "no_errors_with_metadata",
			statsSummaryFail:      false,
			podsFail:              false,
			extraMetadataLabels:   []kubelet.MetadataLabel{kubelet.MetadataLabelContainerID},
			metricGroupsToCollect: allMetricGroups,
		},
		{
			name:                  "stats_summary_endpoint_error",
			statsSummaryFail:      true,
			podsFail:              false,
			extraMetadataLabels:   nil,
			metricGroupsToCollect: allMetricGroups,
			expectedErr:           "call to /stats/summary endpoint failed",
		},
		{
			name:                  "pods_endpoint_error",
			statsSummaryFail:      false,
			podsFail:              true,
			extraMetadataLabels:   []kubelet.MetadataLabel{kubelet.MetadataLabelContainerID},
			metricGroupsToCollect: allMetricGroups,
			expectedErr:           "call to /pods endpoint failed",
			partialErr:            true,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			core, observedLogs := observer.New(zap.ErrorLevel)
			logger := zap.New(core)
			settings := receivertest.NewNopSettings(metadata.Type)
			settings.Logger = logger
			options := &scraperOptions{
				extraMetadataLabels:   test.extraMetadataLabels,
				metricGroupsToCollect: test.metricGroupsToCollect,
			}
			r, err := newKubeletScraper(
				&fakeRestClient{
					statsSummaryFail: test.statsSummaryFail,
					podsFail:         test.podsFail,
				},
				settings,
				options,
				metadata.NewDefaultMetricsBuilderConfig(),
				"",
			)
			require.NoError(t, err)

			md, err := r.ScrapeMetrics(t.Context())
			switch {
			case test.expectedErr == "":
				require.NoError(t, err)
			case test.partialErr:
				require.True(t, scrapererror.IsPartialScrapeError(err))
				require.ErrorContains(t, err, test.expectedErr)
				require.Positive(t, md.DataPointCount())
			default:
				require.ErrorContains(t, err, test.expectedErr)
			}
			// The scraper must not log endpoint errors itself; scraperhelper logs the returned error.
			require.Equal(t, 0, observedLogs.Len())
		})
	}
}

var _ kubelet.RestClient = (*fakeRestClient)(nil)

type fakeRestClient struct {
	statsSummaryFail bool
	podsFail         bool

	// statsSummaryFiles, if non-empty, is consulted instead of the default
	// testdata/stats-summary.json: each call to StatsSummary returns the next file in
	// the list, and the last file is repeated for any calls beyond the list's length.
	// This allows tests to simulate consecutive scrapes returning different data.
	statsSummaryFiles     []string
	statsSummaryCallCount int

	// advanceCPU, when true (and statsSummaryFiles is empty), makes each call to
	// StatsSummary return the default summary with every CPU sample time and
	// cumulative usageCoreNanoSeconds advanced by 2s per call, so the scrape-based
	// CPU usage of every resource is 1 core from the second scrape onwards.
	advanceCPU bool
}

// primeScrape performs a scrape whose result is discarded, so that the scrape-based
// CPU usage calculation has a previous sample to compute the rate against.
func primeScrape(t *testing.T, r scraper.Metrics) {
	t.Helper()
	_, err := r.ScrapeMetrics(t.Context())
	require.NoError(t, err)
}

func advancedSummary(n int) ([]byte, error) {
	data, err := os.ReadFile("testdata/stats-summary.json")
	if err != nil {
		return nil, err
	}
	var summary stats.Summary
	if err := json.Unmarshal(data, &summary); err != nil {
		return nil, err
	}
	shift := func(c *stats.CPUStats) {
		if c == nil {
			return
		}
		c.Time = metav1.NewTime(c.Time.Add(time.Duration(n) * 2 * time.Second))
		if c.UsageCoreNanoSeconds != nil {
			v := *c.UsageCoreNanoSeconds + uint64(n)*2_000_000_000
			c.UsageCoreNanoSeconds = &v
		}
	}
	shift(summary.Node.CPU)
	for i := range summary.Node.SystemContainers {
		shift(summary.Node.SystemContainers[i].CPU)
	}
	for i := range summary.Pods {
		shift(summary.Pods[i].CPU)
		for j := range summary.Pods[i].Containers {
			shift(summary.Pods[i].Containers[j].CPU)
		}
	}
	return json.Marshal(summary)
}

func (f *fakeRestClient) StatsSummary(context.Context) ([]byte, error) {
	if f.statsSummaryFail {
		return nil, errors.New("")
	}
	file := "testdata/stats-summary.json"
	if len(f.statsSummaryFiles) > 0 {
		idx := f.statsSummaryCallCount
		if idx >= len(f.statsSummaryFiles) {
			idx = len(f.statsSummaryFiles) - 1
		}
		file = f.statsSummaryFiles[idx]
	}
	n := f.statsSummaryCallCount
	f.statsSummaryCallCount++
	if f.advanceCPU && len(f.statsSummaryFiles) == 0 {
		return advancedSummary(n)
	}
	return os.ReadFile(file)
}

func (f *fakeRestClient) Pods(context.Context) ([]byte, error) {
	if f.podsFail {
		return nil, errors.New("")
	}
	return os.ReadFile("testdata/pods.json")
}

func TestScraperNodeInfoFollowsNodeUpdates(t *testing.T) {
	watcherStarted := make(chan struct{})
	var watcherStartedOnce sync.Once
	client := fake.NewClientset()
	client.PrependWatchReactor("*", func(action clienttesting.Action) (handled bool, ret watch.Interface, err error) {
		w, err := client.Tracker().Watch(action.GetResource(), action.GetNamespace())
		if err != nil {
			return false, nil, err
		}
		// The informer may re-watch; only signal the first start.
		watcherStartedOnce.Do(func() { close(watcherStarted) })
		return true, w, nil
	})

	const nodeName = "worker-42"
	ks := &kubeletScraper{
		logger:       zap.NewNop(),
		nodeInformer: k8sconfig.NewNodeSharedInformer(client, nodeName, 5*time.Minute),
		stopCh:       make(chan struct{}),
		nodeInfo:     &kubelet.NodeInfo{},
	}
	require.NoError(t, ks.start(t.Context(), componenttest.NewNopHost()))
	defer func() { require.NoError(t, ks.shutdown(t.Context())) }()

	select {
	case <-watcherStarted:
	case <-time.After(10 * time.Second):
		t.Fatal("node watcher did not start")
	}
	node := getNodeWithCPUCapacity(nodeName, 8)
	_, err := client.CoreV1().Nodes().Create(t.Context(), node, metav1.CreateOptions{})
	require.NoError(t, err)
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		assert.InDelta(c, 8.0, ks.node().CPUCapacity, 0)
	}, 10*time.Second, 100*time.Millisecond, "node add not reflected in node info")

	// Simulate a node resize: capacity changes must be picked up by the update handler.
	updated := node.DeepCopy()
	updated.Status.Capacity["cpu"] = resource.MustParse("16")
	updated.Status.Capacity["memory"] = resource.MustParse("32Gi")
	_, err = client.CoreV1().Nodes().Update(t.Context(), updated, metav1.UpdateOptions{})
	require.NoError(t, err)
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		n := ks.node()
		assert.InDelta(c, 16.0, n.CPUCapacity, 0)
		assert.InDelta(c, float64(32*1024*1024*1024), n.MemoryCapacity, 0)
	}, 10*time.Second, 100*time.Millisecond, "node update not reflected in node info")
}
