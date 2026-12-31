// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package kubelet

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/receiver/receivertest"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	stats "k8s.io/kubelet/pkg/apis/stats/v1alpha1"

	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/kubeletstatsreceiver/internal/metadata"
)

type fakeRestClient struct{}

func (fakeRestClient) StatsSummary(context.Context) ([]byte, error) {
	return os.ReadFile("../../testdata/stats-summary.json")
}

func (fakeRestClient) Pods(context.Context) ([]byte, error) {
	return os.ReadFile("../../testdata/pods.json")
}

func TestMetricAccumulator(t *testing.T) {
	rc := &fakeRestClient{}
	statsProvider := NewStatsProvider(rc)
	summary, _ := statsProvider.StatsSummary(t.Context())
	metadataProvider := NewMetadataProvider(rc)
	podsMetadata, _ := metadataProvider.Pods(t.Context())
	k8sMetadata := NewMetadata([]MetadataLabel{MetadataLabelContainerID}, podsMetadata, NodeInfo{}, nil)
	mbs := &metadata.MetricsBuilders{
		NodeMetricsBuilder:      metadata.NewMetricsBuilder(metadata.NewDefaultMetricsBuilderConfig(), receivertest.NewNopSettings(metadata.Type)),
		PodMetricsBuilder:       metadata.NewMetricsBuilder(metadata.NewDefaultMetricsBuilderConfig(), receivertest.NewNopSettings(metadata.Type)),
		ContainerMetricsBuilder: metadata.NewMetricsBuilder(metadata.NewDefaultMetricsBuilderConfig(), receivertest.NewNopSettings(metadata.Type)),
		OtherMetricsBuilder:     metadata.NewMetricsBuilder(metadata.NewDefaultMetricsBuilderConfig(), receivertest.NewNopSettings(metadata.Type)),
	}
	ifaces := map[MetricGroup]bool{
		NodeMetricGroup: true,
		PodMetricGroup:  true,
	}
	requireMetricsOk(t, mustMetricsData(t, summary, k8sMetadata, ValidMetricGroups, ifaces, mbs, NewCPUUsageCalculator()))
	// Disable all groups
	mbs.NodeMetricsBuilder.Reset()
	mbs.PodMetricsBuilder.Reset()
	mbs.OtherMetricsBuilder.Reset()
	require.Empty(t, mustMetricsData(t, summary, k8sMetadata, map[MetricGroup]bool{}, map[MetricGroup]bool{}, mbs, NewCPUUsageCalculator()))
}

// mustMetricsData calls MetricsData and requires that no resource was skipped.
func mustMetricsData(
	t *testing.T,
	summary *stats.Summary,
	md Metadata,
	metricGroupsToCollect map[MetricGroup]bool,
	allNetworkInterfaces map[MetricGroup]bool,
	mbs *metadata.MetricsBuilders,
	cpuUsageCalculator *CPUUsageCalculator,
) []pmetric.Metrics {
	t.Helper()
	mds, _, errs := MetricsData(summary, md, metricGroupsToCollect, allNetworkInterfaces, mbs, cpuUsageCalculator)
	require.Empty(t, errs)
	return mds
}

func requireMetricsOk(t *testing.T, mds []pmetric.Metrics) {
	for _, md := range mds {
		for i := 0; i < md.ResourceMetrics().Len(); i++ {
			rm := md.ResourceMetrics().At(i)
			requireResourceOk(t, rm.Resource())
			for j := 0; j < rm.ScopeMetrics().Len(); j++ {
				ilm := rm.ScopeMetrics().At(j)
				require.Equal(t, "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/kubeletstatsreceiver", ilm.Scope().Name())
				for k := 0; k < ilm.Metrics().Len(); k++ {
					requireMetricOk(t, ilm.Metrics().At(k))
				}
			}
		}
	}
}

func requireMetricOk(t *testing.T, m pmetric.Metric) {
	require.NotEmpty(t, m.Name())
	require.NotEqual(t, pmetric.MetricTypeEmpty, m.Type())
	switch m.Type() {
	case pmetric.MetricTypeGauge:
		gauge := m.Gauge()
		for i := 0; i < gauge.DataPoints().Len(); i++ {
			dp := gauge.DataPoints().At(i)
			require.NotZero(t, dp.Timestamp())
			requirePointOk(t, dp)
		}
	case pmetric.MetricTypeSum:
		sum := m.Sum()
		require.Equal(t, pmetric.AggregationTemporalityCumulative, sum.AggregationTemporality())
		for i := 0; i < sum.DataPoints().Len(); i++ {
			dp := sum.DataPoints().At(i)
			// Start time is required for cumulative metrics. Make assertions
			// around start time only when dealing with one or when it is set.
			require.NotZero(t, dp.StartTimestamp())
			require.NotZero(t, dp.Timestamp())
			require.Less(t, dp.StartTimestamp(), dp.Timestamp())
			requirePointOk(t, dp)
		}
	case pmetric.MetricTypeEmpty:
	case pmetric.MetricTypeHistogram:
	case pmetric.MetricTypeExponentialHistogram:
	case pmetric.MetricTypeSummary:
	}
}

func requirePointOk(t *testing.T, point pmetric.NumberDataPoint) {
	require.NotZero(t, point.Timestamp())
	require.NotEqual(t, pmetric.NumberDataPointValueTypeEmpty, point.ValueType())
}

func requireResourceOk(t *testing.T, resource pcommon.Resource) {
	require.NotZero(t, resource.Attributes().Len())
}

func TestWorkingSetMem(t *testing.T) {
	metrics := indexedFakeMetrics(fakeMetrics())
	requireContains(t, metrics, "k8s.pod.memory.working_set")
	requireContains(t, metrics, "container.memory.working_set")

	nodeWsMetrics := metrics["k8s.node.memory.working_set"]
	value := nodeWsMetrics[0].Gauge().DataPoints().At(0).IntValue()
	require.Equal(t, int64(1234567890), value)
}

func TestPageFaults(t *testing.T) {
	metrics := indexedFakeMetrics(fakeMetrics())
	requireContains(t, metrics, "k8s.pod.memory.page_faults")
	requireContains(t, metrics, "container.memory.page_faults")

	nodePageFaults := metrics["k8s.node.memory.page_faults"]
	value := nodePageFaults[0].Gauge().DataPoints().At(0).IntValue()
	require.Equal(t, int64(12345), value)
}

func TestMajorPageFaults(t *testing.T) {
	metrics := indexedFakeMetrics(fakeMetrics())
	requireContains(t, metrics, "k8s.pod.memory.major_page_faults")
	requireContains(t, metrics, "container.memory.major_page_faults")

	nodePageFaults := metrics["k8s.node.memory.major_page_faults"]
	value := nodePageFaults[0].Gauge().DataPoints().At(0).IntValue()
	require.Equal(t, int64(12), value)
}

func TestUptime(t *testing.T) {
	rc := &fakeRestClient{}
	statsProvider := NewStatsProvider(rc)
	summary, _ := statsProvider.StatsSummary(t.Context())
	mgs := map[MetricGroup]bool{
		ContainerMetricGroup: true,
		PodMetricGroup:       true,
		NodeMetricGroup:      true,
	}
	ifaces := map[MetricGroup]bool{
		NodeMetricGroup: true,
		PodMetricGroup:  true,
	}

	cfg := metadata.NewDefaultMetricsBuilderConfig()
	cfg.Metrics.K8sNodeUptime.Enabled = true
	cfg.Metrics.K8sPodUptime.Enabled = true
	cfg.Metrics.ContainerUptime.Enabled = true

	mbs := &metadata.MetricsBuilders{
		NodeMetricsBuilder:      metadata.NewMetricsBuilder(cfg, receivertest.NewNopSettings(metadata.Type)),
		PodMetricsBuilder:       metadata.NewMetricsBuilder(cfg, receivertest.NewNopSettings(metadata.Type)),
		ContainerMetricsBuilder: metadata.NewMetricsBuilder(cfg, receivertest.NewNopSettings(metadata.Type)),
	}

	metrics := indexedFakeMetrics(mustMetricsData(t, summary, Metadata{}, mgs, ifaces, mbs, NewCPUUsageCalculator()))

	requireContains(t, metrics, "k8s.node.uptime")
	requireContains(t, metrics, "k8s.pod.uptime")
	requireContains(t, metrics, "container.uptime")
}

func TestEmitMetrics(t *testing.T) {
	metrics := indexedFakeMetrics(fakeMetrics())
	metricNames := []string{
		"k8s.node.network.io",
		"k8s.node.network.errors",
		"k8s.pod.network.io",
		"k8s.pod.network.errors",
	}
	for _, name := range metricNames {
		requireContains(t, metrics, name)
		metric := metrics[name][0]
		for i := 0; i < metric.Sum().DataPoints().Len(); i++ {
			dp := metric.Sum().DataPoints().At(i)
			_, found := dp.Attributes().Get("direction")
			require.True(t, found, "expected direction attribute")
		}
	}
}

func TestRlimit(t *testing.T) {
	rc := &fakeRestClient{}
	statsProvider := NewStatsProvider(rc)
	summary, _ := statsProvider.StatsSummary(t.Context())
	mgs := map[MetricGroup]bool{
		NodeMetricGroup: true,
	}
	ifaces := map[MetricGroup]bool{}

	cfg := metadata.NewDefaultMetricsBuilderConfig()
	cfg.Metrics.K8sNodePidUsage.Enabled = true
	cfg.Metrics.K8sNodePidLimit.Enabled = true

	mbs := &metadata.MetricsBuilders{
		NodeMetricsBuilder: metadata.NewMetricsBuilder(cfg, receivertest.NewNopSettings(metadata.Type)),
	}

	mds := mustMetricsData(t, summary, Metadata{}, mgs, ifaces, mbs, NewCPUUsageCalculator())
	requireMetricsOk(t, mds)
	metrics := indexedFakeMetrics(mds)

	requireContains(t, metrics, "k8s.node.pid.usage")
	requireContains(t, metrics, "k8s.node.pid.limit")

	usageMetrics := metrics["k8s.node.pid.usage"]
	require.Len(t, usageMetrics, 1)
	dp := usageMetrics[0].Sum().DataPoints().At(0)
	require.Equal(t, int64(438), dp.IntValue())

	limitMetrics := metrics["k8s.node.pid.limit"]
	require.Len(t, limitMetrics, 1)
	require.Equal(t, int64(32768), limitMetrics[0].Sum().DataPoints().At(0).IntValue())
}

func TestPodFilesystemInodeUsed(t *testing.T) {
	used := uint64(42)
	zero := uint64(0)
	startTime := metav1.NewTime(time.Now().Add(-time.Hour))
	summary := &stats.Summary{Pods: []stats.PodStats{
		{PodRef: stats.PodReference{Name: "with-inodes", UID: "uid-1"}, StartTime: startTime, EphemeralStorage: &stats.FsStats{InodesUsed: &used}},
		{PodRef: stats.PodReference{Name: "zero-inodes", UID: "uid-4"}, StartTime: startTime, EphemeralStorage: &stats.FsStats{InodesUsed: &zero}},
		{PodRef: stats.PodReference{Name: "nil-inodes", UID: "uid-2"}, StartTime: startTime, EphemeralStorage: &stats.FsStats{}},
		{PodRef: stats.PodReference{Name: "nil-ephemeral-storage", UID: "uid-3"}, StartTime: startTime},
	}}

	cfg := metadata.NewDefaultMetricsBuilderConfig()
	cfg.Metrics.K8sPodFilesystemInodeUsed.Enabled = true
	mbs := &metadata.MetricsBuilders{
		PodMetricsBuilder: metadata.NewMetricsBuilder(cfg, receivertest.NewNopSettings(metadata.Type)),
	}

	mds := mustMetricsData(t, summary, Metadata{}, map[MetricGroup]bool{PodMetricGroup: true}, map[MetricGroup]bool{}, mbs, NewCPUUsageCalculator())
	requireMetricsOk(t, mds)

	// Only pods reporting InodesUsed emit the metric, including a zero value.
	got := map[string]int64{}
	for _, md := range mds {
		for i := 0; i < md.ResourceMetrics().Len(); i++ {
			rm := md.ResourceMetrics().At(i)
			podName, ok := rm.Resource().Attributes().Get("k8s.pod.name")
			require.True(t, ok)
			for j := 0; j < rm.ScopeMetrics().Len(); j++ {
				ms := rm.ScopeMetrics().At(j).Metrics()
				for k := 0; k < ms.Len(); k++ {
					if m := ms.At(k); m.Name() == "k8s.pod.filesystem.inode.used" {
						require.False(t, m.Sum().IsMonotonic())
						require.Equal(t, 1, m.Sum().DataPoints().Len())
						got[podName.Str()] = m.Sum().DataPoints().At(0).IntValue()
					}
				}
			}
		}
	}
	require.Equal(t, map[string]int64{"with-inodes": 42, "zero-inodes": 0}, got)
}

func requireContains(t *testing.T, metrics map[string][]pmetric.Metric, metricName string) {
	_, found := metrics[metricName]
	require.True(t, found)
}

func indexedFakeMetrics(mds []pmetric.Metrics) map[string][]pmetric.Metric {
	metrics := make(map[string][]pmetric.Metric)
	for _, md := range mds {
		for i := 0; i < md.ResourceMetrics().Len(); i++ {
			rm := md.ResourceMetrics().At(i)
			for j := 0; j < rm.ScopeMetrics().Len(); j++ {
				ilm := rm.ScopeMetrics().At(j)
				for k := 0; k < ilm.Metrics().Len(); k++ {
					m := ilm.Metrics().At(k)
					metricName := m.Name()
					list := metrics[metricName]
					list = append(list, m)
					metrics[metricName] = list
				}
			}
		}
	}
	return metrics
}

func fakeMetrics() []pmetric.Metrics {
	rc := &fakeRestClient{}
	statsProvider := NewStatsProvider(rc)
	summary, _ := statsProvider.StatsSummary(context.Background())
	mgs := map[MetricGroup]bool{
		ContainerMetricGroup: true,
		PodMetricGroup:       true,
		NodeMetricGroup:      true,
	}
	ifaces := map[MetricGroup]bool{
		NodeMetricGroup: true,
		PodMetricGroup:  true,
	}
	mbs := &metadata.MetricsBuilders{
		NodeMetricsBuilder:      metadata.NewMetricsBuilder(metadata.NewDefaultMetricsBuilderConfig(), receivertest.NewNopSettings(metadata.Type)),
		PodMetricsBuilder:       metadata.NewMetricsBuilder(metadata.NewDefaultMetricsBuilderConfig(), receivertest.NewNopSettings(metadata.Type)),
		ContainerMetricsBuilder: metadata.NewMetricsBuilder(metadata.NewDefaultMetricsBuilderConfig(), receivertest.NewNopSettings(metadata.Type)),
		OtherMetricsBuilder:     metadata.NewMetricsBuilder(metadata.NewDefaultMetricsBuilderConfig(), receivertest.NewNopSettings(metadata.Type)),
	}
	mds, _, _ := MetricsData(summary, Metadata{}, mgs, ifaces, mbs, NewCPUUsageCalculator())
	return mds
}
