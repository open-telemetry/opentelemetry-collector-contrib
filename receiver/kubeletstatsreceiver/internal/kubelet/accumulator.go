// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package kubelet // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/kubeletstatsreceiver/internal/kubelet"

import (
	"fmt"
	"time"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/pmetric"
	v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	stats "k8s.io/kubelet/pkg/apis/stats/v1alpha1"

	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/kubeletstatsreceiver/internal/metadata"
)

type MetricGroup string

// Values for MetricGroup enum.
const (
	ContainerMetricGroup = MetricGroup("container")
	PodMetricGroup       = MetricGroup("pod")
	NodeMetricGroup      = MetricGroup("node")
	VolumeMetricGroup    = MetricGroup("volume")
)

// ValidMetricGroups map of valid metrics.
var ValidMetricGroups = map[MetricGroup]bool{
	ContainerMetricGroup: true,
	PodMetricGroup:       true,
	NodeMetricGroup:      true,
	VolumeMetricGroup:    true,
}

type metricDataAccumulator struct {
	m        []pmetric.Metrics
	metadata Metadata
	// errs holds one error per container or volume whose metrics were skipped
	// because its metadata could not be resolved.
	errs []error
	// droppedPoints is the number of data points discarded together with
	// the containers and volumes in errs.
	droppedPoints         int
	metricGroupsToCollect map[MetricGroup]bool
	allNetworkInterfaces  map[MetricGroup]bool
	time                  time.Time
	mbs                   *metadata.MetricsBuilders
	cpuUsageCalculator    *CPUUsageCalculator
}

func addUptimeMetric(mb *metadata.MetricsBuilder, uptimeMetric metadata.RecordIntDataPointFunc, startTime v1.Time, currentTime pcommon.Timestamp) {
	if !startTime.IsZero() {
		value := int64(time.Since(startTime.Time).Seconds())
		uptimeMetric(mb, currentTime, value)
	}
}

func (a *metricDataAccumulator) nodeStats(s stats.NodeStats) {
	if !a.metricGroupsToCollect[NodeMetricGroup] {
		return
	}

	currentTime := pcommon.NewTimestampFromTime(a.time)
	addUptimeMetric(a.mbs.NodeMetricsBuilder, metadata.NodeUptimeMetrics.Uptime, s.StartTime, currentTime)
	addCPUMetrics(a.mbs.NodeMetricsBuilder, metadata.NodeCPUMetrics, s.CPU, currentTime, resources{}, 0, a.cpuUsageCalculator, "node/"+s.NodeName)
	addMemoryMetrics(a.mbs.NodeMetricsBuilder, metadata.NodeMemoryMetrics, s.Memory, currentTime, resources{}, 0)
	addFilesystemMetrics(a.mbs.NodeMetricsBuilder, metadata.NodeFilesystemMetrics, s.Fs, currentTime)
	addNetworkMetrics(a.mbs.NodeMetricsBuilder, metadata.NodeNetworkMetrics, s.Network, currentTime, a.allNetworkInterfaces[NodeMetricGroup])
	addRlimitMetrics(a.mbs.NodeMetricsBuilder, s.Rlimit, currentTime)
	// todo s.Runtime.ImageFs
	rb := a.mbs.NodeMetricsBuilder.NewResourceBuilder()
	rb.SetK8sNodeName(s.NodeName)
	a.m = append(a.m, a.mbs.NodeMetricsBuilder.Emit(
		metadata.WithStartTimeOverride(pcommon.NewTimestampFromTime(s.StartTime.Time)),
		metadata.WithResource(rb.Emit()),
	))

	for i := range s.SystemContainers {
		cs := &s.SystemContainers[i]
		rb := a.mbs.NodeMetricsBuilder.NewResourceBuilder()
		rb.SetK8sNodeName(s.NodeName)
		rb.SetK8sNodeSystemContainerName(cs.Name)

		addCPUMetrics(a.mbs.NodeMetricsBuilder, metadata.SystemContainerCPUMetrics, cs.CPU, currentTime, resources{}, 0, a.cpuUsageCalculator, "node-system-container/"+s.NodeName+"/"+cs.Name)
		addMemoryMetrics(a.mbs.NodeMetricsBuilder, metadata.SystemContainerMemoryMetrics, cs.Memory, currentTime, resources{}, 0)

		a.m = append(a.m, a.mbs.NodeMetricsBuilder.Emit(
			metadata.WithStartTimeOverride(pcommon.NewTimestampFromTime(cs.StartTime.Time)),
			metadata.WithResource(rb.Emit()),
		))
	}
}

func (a *metricDataAccumulator) podStats(s *stats.PodStats) {
	if !a.metricGroupsToCollect[PodMetricGroup] {
		return
	}

	currentTime := pcommon.NewTimestampFromTime(a.time)
	addUptimeMetric(a.mbs.PodMetricsBuilder, metadata.PodUptimeMetrics.Uptime, s.StartTime, currentTime)
	addCPUMetrics(a.mbs.PodMetricsBuilder, metadata.PodCPUMetrics, s.CPU, currentTime, a.metadata.podResources[s.PodRef.UID], a.metadata.nodeInfo.CPUCapacity, a.cpuUsageCalculator, "pod/"+s.PodRef.UID)
	addMemoryMetrics(a.mbs.PodMetricsBuilder, metadata.PodMemoryMetrics, s.Memory, currentTime, a.metadata.podResources[s.PodRef.UID], a.metadata.nodeInfo.MemoryCapacity)
	addFilesystemMetrics(a.mbs.PodMetricsBuilder, metadata.PodFilesystemMetrics, s.EphemeralStorage, currentTime)
	addNetworkMetrics(a.mbs.PodMetricsBuilder, metadata.PodNetworkMetrics, s.Network, currentTime, a.allNetworkInterfaces[PodMetricGroup])

	rb := a.mbs.PodMetricsBuilder.NewResourceBuilder()
	rb.SetK8sPodUID(s.PodRef.UID)
	rb.SetK8sPodName(s.PodRef.Name)
	rb.SetK8sNamespaceName(s.PodRef.Namespace)
	a.m = append(a.m, a.mbs.PodMetricsBuilder.Emit(
		metadata.WithStartTimeOverride(pcommon.NewTimestampFromTime(s.StartTime.Time)),
		metadata.WithResource(rb.Emit()),
	))
}

func (a *metricDataAccumulator) containerStats(sPod *stats.PodStats, s *stats.ContainerStats) {
	if !a.metricGroupsToCollect[ContainerMetricGroup] {
		return
	}

	rb := a.mbs.ContainerMetricsBuilder.NewResourceBuilder()
	res, resErr := getContainerResource(rb, sPod, s, a.metadata)

	currentTime := pcommon.NewTimestampFromTime(a.time)
	resourceKey := sPod.PodRef.UID + s.Name
	addUptimeMetric(a.mbs.ContainerMetricsBuilder, metadata.ContainerUptimeMetrics.Uptime, s.StartTime, currentTime)
	addCPUMetrics(a.mbs.ContainerMetricsBuilder, metadata.ContainerCPUMetrics, s.CPU, currentTime, a.metadata.containerResources[resourceKey], a.metadata.nodeInfo.CPUCapacity, a.cpuUsageCalculator, "container/"+resourceKey)
	addMemoryMetrics(a.mbs.ContainerMetricsBuilder, metadata.ContainerMemoryMetrics, s.Memory, currentTime, a.metadata.containerResources[resourceKey], a.metadata.nodeInfo.MemoryCapacity)
	addFilesystemMetrics(a.mbs.ContainerMetricsBuilder, metadata.ContainerFilesystemMetrics, s.Rootfs, currentTime)

	addEphemeralStorageMetrics(a.mbs.ContainerMetricsBuilder, metadata.ContainerEphemeralStorageMetrics, s.Rootfs, metadata.AttributeFsTypeRootfs, currentTime)
	addEphemeralStorageMetrics(a.mbs.ContainerMetricsBuilder, metadata.ContainerEphemeralStorageMetrics, s.Logs, metadata.AttributeFsTypeLogs, currentTime)

	// Metrics are recorded even when the metadata lookup failed, so that the
	// number of discarded data points can be reported.
	md := a.mbs.ContainerMetricsBuilder.Emit(
		metadata.WithStartTimeOverride(pcommon.NewTimestampFromTime(s.StartTime.Time)),
		metadata.WithResource(res),
	)
	if resErr != nil {
		a.drop(md, fmt.Errorf("failed to fetch metadata for container %q in pod %q, skipping its metrics: %w", s.Name, sPod.PodRef.Name, resErr))
		return
	}
	a.m = append(a.m, md)
}

func (a *metricDataAccumulator) volumeStats(sPod *stats.PodStats, s *stats.VolumeStats) {
	if !a.metricGroupsToCollect[VolumeMetricGroup] {
		return
	}

	rb := a.mbs.OtherMetricsBuilder.NewResourceBuilder()
	res, resErr := getVolumeResourceOptions(rb, sPod, s, a.metadata)

	currentTime := pcommon.NewTimestampFromTime(a.time)
	addVolumeMetrics(a.mbs.OtherMetricsBuilder, metadata.K8sVolumeMetrics, s, currentTime)

	// Metrics are recorded even when the metadata lookup failed, so that the
	// number of discarded data points can be reported.
	md := a.mbs.OtherMetricsBuilder.Emit(metadata.WithResource(res))
	if resErr != nil {
		a.drop(md, fmt.Errorf("failed to fetch metadata for volume %q in pod %q, skipping its metrics: %w", s.Name, sPod.PodRef.Name, resErr))
		return
	}
	a.m = append(a.m, md)
}

// drop discards md and records err together with the number of data points
// that were discarded.
func (a *metricDataAccumulator) drop(md pmetric.Metrics, err error) {
	a.errs = append(a.errs, err)
	a.droppedPoints += md.DataPointCount()
}
