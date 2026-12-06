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
var semconvCompliantMetrics = []string{
	"container.cpu.time",
	"k8s.node.cpu.time",
	"k8s.pod.cpu.time",
}

// semconvV1CompliantMetrics lists the receiver metrics that match a
// release_candidate (or stable) definition only when the
// receiver.kubelet_stats.EmitV1K8sConventions feature gate is enabled.
var semconvV1CompliantMetrics = []string{
	"container.memory.available",
	"container.memory.rss",
	"container.memory.usage",
	"container.memory.working_set",
	"k8s.container.cpu.limit.utilization",
	"k8s.container.cpu.request.utilization",
	"k8s.container.memory.limit.utilization",
	"k8s.container.memory.request.utilization",
	"k8s.pod.cpu.limit.utilization",
	"k8s.pod.cpu.request.utilization",
	"k8s.pod.memory.limit.utilization",
	"k8s.pod.memory.request.utilization",
}

// TestSemconvCompliance checks the container, pod and node metrics, and the
// resource attributes they carry, against semantic conventions.
func TestSemconvCompliance(t *testing.T) {
	testSemconvCompliance(t, semconvCompliantMetrics, nil)
}

// TestSemconvComplianceV1 checks the metrics emitted with the
// receiver.kubelet_stats.EmitV1K8sConventions feature gate enabled.
func TestSemconvComplianceV1(t *testing.T) {
	defer testutil.SetFeatureGateForTest(t, metadata.ReceiverKubeletStatsEmitV1K8sConventionsFeatureGate, true)()
	testSemconvCompliance(t, slices.Concat(semconvCompliantMetrics, semconvV1CompliantMetrics), map[string][]string{
		"container": {
			"k8s.container.cpu.limit.utilization",
			"k8s.container.cpu.request.utilization",
			"k8s.container.memory.limit.utilization",
			"k8s.container.memory.request.utilization",
		},
		"pod": {
			"k8s.pod.cpu.limit.utilization",
			"k8s.pod.cpu.request.utilization",
			"k8s.pod.memory.limit.utilization",
			"k8s.pod.memory.request.utilization",
		},
	})
}

// testSemconvCompliance validates the compliant metrics of each metric group
// with Weaver. expected lists, per group, metrics that must be among them.
func testSemconvCompliance(t *testing.T, compliant []string, expected map[string][]string) {
	for name, group := range map[string]kubelet.MetricGroup{
		"container": kubelet.ContainerMetricGroup,
		"pod":       kubelet.PodMetricGroup,
		"node":      kubelet.NodeMetricGroup,
	} {
		t.Run(name, func(t *testing.T) {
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
				semconvMetricsBuilderConfig(),
				"worker-42",
			)
			require.NoError(t, err)

			primeScrape(t, r)
			md, err := r.ScrapeMetrics(t.Context())
			require.NoError(t, err)

			keepSemconvCompliantMetrics(md, compliant)
			require.Positive(t, md.MetricCount(), "expected at least one semconv-compliant metric")
			require.Subset(t, metricNames(md), expected[name])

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
// compliant, along with the scopes and resources left empty.
func keepSemconvCompliantMetrics(md pmetric.Metrics, compliant []string) {
	md.ResourceMetrics().RemoveIf(func(rm pmetric.ResourceMetrics) bool {
		rm.ScopeMetrics().RemoveIf(func(sm pmetric.ScopeMetrics) bool {
			sm.Metrics().RemoveIf(func(m pmetric.Metric) bool {
				return !slices.Contains(compliant, m.Name())
			})
			return sm.Metrics().Len() == 0
		})
		return rm.ScopeMetrics().Len() == 0
	})
}
