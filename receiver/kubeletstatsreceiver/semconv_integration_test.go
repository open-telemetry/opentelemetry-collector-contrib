// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build integration

package kubeletstatsreceiver

// These tests validate the metrics that the receiver emits against the
// OpenTelemetry semantic conventions, using a Weaver live-check container via
// pkg/semconvtest. The check runs against the released semantic-conventions
// version that the receiver declares as sem_conv_version in metadata.yaml,
// pinned with semconvtest.WithRegistry, so that unreleased changes on the
// main branch of the registry do not affect the result.

import (
	"maps"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/receiver/receivertest"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/common/testutil"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/semconvtest"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/kubeletstatsreceiver/internal/kubelet"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/kubeletstatsreceiver/internal/metadata"
)

// semconvRegistry must match sem_conv_version in metadata.yaml.
const semconvRegistry = "https://github.com/open-telemetry/semantic-conventions.git@v1.45.0[model]"

// semconvCompliantMetrics lists the receiver metrics whose name, type, unit
// and attributes already match a release_candidate (or stable) definition
// in a released version of the semantic conventions. Metrics that still need
// a migration (type change, rename) are intentionally left out and must be
// added here once they are promoted.
var semconvCompliantMetrics = map[kubelet.MetricGroup][]string{
	kubelet.ContainerMetricGroup: {
		"container.cpu.time",
		"container.cpu.usage",
	},
	kubelet.NodeMetricGroup: {
		"k8s.node.cpu.time",
		"k8s.node.cpu.usage",
		"k8s.node.filesystem.inode.count",
		"k8s.node.filesystem.inode.free",
	},
	kubelet.PodMetricGroup: {
		"k8s.pod.cpu.time",
		"k8s.pod.cpu.usage",
	},
}

// semconvV1CompliantMetrics lists the metrics that match a
// release_candidate (or stable) definition only when the
// receiver.kubelet_stats.EmitV1K8sConventions feature gate is enabled.
var semconvV1CompliantMetrics = map[kubelet.MetricGroup][]string{
	kubelet.ContainerMetricGroup: {
		"container.filesystem.available",
		"container.filesystem.capacity",
		"container.filesystem.usage",
		"container.memory.available",
		"container.memory.rss",
		"container.memory.usage",
		"container.memory.working_set",
		"k8s.container.cpu.limit.utilization",
		"k8s.container.cpu.request.utilization",
		"k8s.container.memory.limit.utilization",
		"k8s.container.memory.request.utilization",
	},
	kubelet.NodeMetricGroup: {
		"k8s.node.filesystem.available",
		"k8s.node.filesystem.capacity",
		"k8s.node.filesystem.usage",
		"k8s.node.memory.available",
		"k8s.node.memory.rss",
		"k8s.node.memory.usage",
		"k8s.node.memory.working_set",
	},
	kubelet.PodMetricGroup: {
		"k8s.pod.cpu.limit.utilization",
		"k8s.pod.cpu.request.utilization",
		"k8s.pod.filesystem.available",
		"k8s.pod.filesystem.capacity",
		"k8s.pod.filesystem.usage",
		"k8s.pod.memory.available",
		"k8s.pod.memory.limit.utilization",
		"k8s.pod.memory.request.utilization",
		"k8s.pod.memory.rss",
		"k8s.pod.memory.usage",
		"k8s.pod.memory.working_set",
	},
}

// TestSemconvCompliance checks the container, pod and node metrics, and the
// resource attributes they carry, against semantic conventions.
func TestSemconvCompliance(t *testing.T) {
	testSemconvCompliance(t, semconvCompliantMetrics)
}

// TestSemconvComplianceV1 checks the metrics emitted with the
// receiver.kubelet_stats.EmitV1K8sConventions feature gate enabled.
func TestSemconvComplianceV1(t *testing.T) {
	defer testutil.SetFeatureGateForTest(t, metadata.ReceiverKubeletStatsEmitV1K8sConventionsFeatureGate, true)()
	compliant := maps.Clone(semconvCompliantMetrics)
	for group, metrics := range semconvV1CompliantMetrics {
		compliant[group] = slices.Concat(compliant[group], metrics)
	}
	testSemconvCompliance(t, compliant)
}

func testSemconvCompliance(t *testing.T, compliant map[kubelet.MetricGroup][]string) {
	for group, expected := range compliant {
		t.Run(string(group), func(t *testing.T) {
			// The node inode metrics are disabled by default.
			metricsConfig := semconvMetricsBuilderConfig()
			metricsConfig.Metrics.K8sNodeFilesystemInodeCount.Enabled = true
			metricsConfig.Metrics.K8sNodeFilesystemInodeFree.Enabled = true

			r, err := newKubeletScraper(
				&fakeRestClient{advanceCPU: true},
				receivertest.NewNopSettings(metadata.Type),
				&scraperOptions{
					metricGroupsToCollect: map[kubelet.MetricGroup]bool{group: true},
					// Since semconv 1.45, container.cpu.time is associated with the
					// container entity, whose identifying attribute container.id is
					// required. The receiver only populates it when opted in.
					extraMetadataLabels: []kubelet.MetadataLabel{kubelet.MetadataLabelContainerID},
				},
				metricsConfig,
				"worker-42",
			)
			require.NoError(t, err)

			primeScrape(t, r)
			md, err := r.ScrapeMetrics(t.Context())
			require.NoError(t, err)

			emitted := keepSemconvCompliantMetrics(md, expected)
			require.ElementsMatch(t, expected, slices.Collect(maps.Keys(emitted)), "expected every semconv-compliant metric to be emitted")

			semconvtest.TestMetrics(t, md, semconvtest.WithRegistry(semconvRegistry))
		})
	}
}

// semconvMetricsBuilderConfig returns the default metrics config with the
// optional {cpu,memory} {limit,request} utilization metrics enabled. With the
// receiver.kubelet_stats.EmitV1K8sConventions feature gate, enabling the
// legacy metrics also enables their semconv counterparts.
func semconvMetricsBuilderConfig() metadata.MetricsBuilderConfig {
	cfg := metadata.NewDefaultMetricsBuilderConfig()
	cfg.Metrics.K8sContainerCPULimitUtilization.Enabled = true
	cfg.Metrics.K8sContainerCPURequestUtilization.Enabled = true
	cfg.Metrics.K8sContainerMemoryLimitUtilization.Enabled = true
	cfg.Metrics.K8sContainerMemoryRequestUtilization.Enabled = true
	cfg.Metrics.K8sPodCPULimitUtilization.Enabled = true
	cfg.Metrics.K8sPodCPURequestUtilization.Enabled = true
	cfg.Metrics.K8sPodMemoryLimitUtilization.Enabled = true
	cfg.Metrics.K8sPodMemoryRequestUtilization.Enabled = true
	return cfg
}

// keepSemconvCompliantMetrics drops every metric that is not listed in
// compliant, along with the scopes and resources left empty, and returns
// the names of the remaining metrics.
func keepSemconvCompliantMetrics(md pmetric.Metrics, compliant []string) map[string]struct{} {
	kept := make(map[string]struct{})
	md.ResourceMetrics().RemoveIf(func(rm pmetric.ResourceMetrics) bool {
		rm.ScopeMetrics().RemoveIf(func(sm pmetric.ScopeMetrics) bool {
			sm.Metrics().RemoveIf(func(m pmetric.Metric) bool {
				name := m.Name()
				if !slices.Contains(compliant, name) {
					return true
				}
				kept[name] = struct{}{}
				return false
			})
			return sm.Metrics().Len() == 0
		})
		return rm.ScopeMetrics().Len() == 0
	})
	return kept
}
