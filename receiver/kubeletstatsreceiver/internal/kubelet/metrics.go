// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package kubelet // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/kubeletstatsreceiver/internal/kubelet"

import (
	"time"

	"go.opentelemetry.io/collector/pdata/pmetric"
	stats "k8s.io/kubelet/pkg/apis/stats/v1alpha1"

	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/kubeletstatsreceiver/internal/metadata"
)

// MetricsData converts the kubelet summary into metrics. The returned int is
// the number of data points dropped for containers and volumes that were
// skipped because their metadata could not be resolved, and the returned errors
// describe those skipped resources; the metrics for everything else are still
// returned.
func MetricsData(
	summary *stats.Summary,
	metadata Metadata,
	metricGroupsToCollect map[MetricGroup]bool,
	allNetworkInterfaces map[MetricGroup]bool,
	mbs *metadata.MetricsBuilders,
	cpuUsageCalculator *CPUUsageCalculator,
) ([]pmetric.Metrics, int, []error) {
	cpuUsageCalculator.startScrape()
	defer cpuUsageCalculator.endScrape()

	acc := &metricDataAccumulator{
		metadata:              metadata,
		metricGroupsToCollect: metricGroupsToCollect,
		allNetworkInterfaces:  allNetworkInterfaces,
		time:                  time.Now(),
		mbs:                   mbs,
		cpuUsageCalculator:    cpuUsageCalculator,
	}
	acc.nodeStats(summary.Node)
	for i := range summary.Pods {
		pod := &summary.Pods[i]
		acc.podStats(pod)
		for j := range pod.Containers {
			containerStats := &pod.Containers[j]
			// propagate the pod resource down to the container
			acc.containerStats(pod, containerStats)
		}

		for j := range pod.VolumeStats {
			volumeStats := &pod.VolumeStats[j]
			// propagate the pod resource down to the container
			acc.volumeStats(pod, volumeStats)
		}
	}
	return acc.m, acc.droppedPoints, acc.errs
}
