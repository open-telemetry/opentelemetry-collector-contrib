// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package k8sclusterreceiver

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/confmap"
	"go.opentelemetry.io/collector/confmap/confmaptest"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/receiver/receivertest"
	"go.uber.org/zap"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/randfill"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/experimentalmetricmetadata"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/pdatatest/pmetrictest"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/k8sclusterreceiver/internal/daemonset"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/k8sclusterreceiver/internal/deployment"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/k8sclusterreceiver/internal/jobs"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/k8sclusterreceiver/internal/metadata"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/k8sclusterreceiver/internal/node"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/k8sclusterreceiver/internal/persistentvolume"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/k8sclusterreceiver/internal/persistentvolumeclaim"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/k8sclusterreceiver/internal/pod"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/k8sclusterreceiver/internal/replicaset"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/k8sclusterreceiver/internal/service"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/k8sclusterreceiver/internal/statefulset"
)

// transformPreserveSeeds is the number of randomly filled objects checked per resource type.
const transformPreserveSeeds = 20

type (
	getMetadataFunc[T any]   func(*T) map[experimentalmetricmetadata.ResourceID]*metadata.KubernetesMetadata
	recordMetricsFunc[T any] func(*metadata.MetricsBuilder, *T, pcommon.Timestamp)
)

// TestTransformPreservesRecordedData checks, for every resource type that is transformed before it is cached by
// the informers, that the metadata and metrics recorded from the transformed object are the same as the ones
// recorded from the original object. Each Transform function keeps an explicit list of fields, so a field that
// GetMetadata or RecordMetrics reads but Transform does not keep would otherwise be silently lost.
func TestTransformPreservesRecordedData(t *testing.T) {
	mbc := allMetricsEnabledConfig(t)
	logger := zap.NewNop()

	t.Run("daemonset", func(t *testing.T) {
		testTransformPreserves(t, mbc, daemonset.Transform, daemonset.GetMetadata, daemonset.RecordMetrics)
	})
	t.Run("deployment", func(t *testing.T) {
		testTransformPreserves(t, mbc, deployment.Transform, deployment.GetMetadata, deployment.RecordMetrics)
	})
	t.Run("job", func(t *testing.T) {
		testTransformPreserves(t, mbc, jobs.Transform, jobs.GetMetadata, jobs.RecordMetrics)
	})
	t.Run("node", func(t *testing.T) {
		testTransformPreserves(t, mbc, node.Transform, node.GetMetadata, node.RecordMetrics)
	})
	t.Run("persistentvolume", func(t *testing.T) {
		testTransformPreserves(t, mbc, persistentvolume.Transform, persistentvolume.GetMetadata, persistentvolume.RecordMetrics)
	})
	t.Run("persistentvolumeclaim", func(t *testing.T) {
		testTransformPreserves(t, mbc, persistentvolumeclaim.Transform, persistentvolumeclaim.GetMetadata, persistentvolumeclaim.RecordMetrics)
	})
	t.Run("replicaset", func(t *testing.T) {
		testTransformPreserves(t, mbc, replicaset.Transform, replicaset.GetMetadata, replicaset.RecordMetrics)
	})
	t.Run("statefulset", func(t *testing.T) {
		testTransformPreserves(t, mbc, statefulset.Transform, statefulset.GetMetadata, statefulset.RecordMetrics)
	})
	t.Run("service", func(t *testing.T) {
		// Service metrics are computed from EndpointSlices, not from the Service itself.
		testTransformPreserves(t, mbc, service.Transform, service.GetMetadata, nil)
	})
	for name, cfg := range map[string]pod.ContainerMetricsConfig{
		"pod":                     {},
		"pod_with_all_containers": {CollectSidecarContainerMetrics: true, CollectAllInitContainerMetrics: true, CollectEphemeralContainerMetrics: true},
	} {
		t.Run(name, func(t *testing.T) {
			testTransformPreserves(t, mbc,
				func(p *corev1.Pod) *corev1.Pod { return pod.Transform(p, cfg) },
				func(p *corev1.Pod) map[experimentalmetricmetadata.ResourceID]*metadata.KubernetesMetadata {
					return pod.GetMetadata(p, metadata.NewStore(), logger, cfg)
				},
				func(mb *metadata.MetricsBuilder, p *corev1.Pod, ts pcommon.Timestamp) {
					pod.RecordMetrics(logger, mb, p, ts, cfg)
				})
		})
	}
}

func testTransformPreserves[T any](t *testing.T, mbc metadata.MetricsBuilderConfig, transform func(*T) *T, getMetadata getMetadataFunc[T], recordMetrics recordMetricsFunc[T]) {
	ts := pcommon.Timestamp(1)
	emit := func(obj *T) pmetric.Metrics {
		mb := metadata.NewMetricsBuilder(mbc, receivertest.NewNopSettings(metadata.Type), metadata.WithStartTime(ts))
		recordMetrics(mb, obj, ts)
		return mb.Emit()
	}

	for seed := range int64(transformPreserveSeeds) {
		// Every field is set so that any field Transform drops changes the recorded data.
		obj := new(T)
		randfill.NewWithSeed(seed).NilChance(0).NumElements(1, 3).Fill(obj)

		wantMetadata := getMetadata(obj)
		var wantMetrics pmetric.Metrics
		if recordMetrics != nil {
			wantMetrics = emit(obj)
		}

		transformed := transform(obj)
		assert.Equal(t, wantMetadata, getMetadata(transformed), "metadata differs after Transform (seed %d)", seed)
		if recordMetrics != nil {
			// Some metrics, such as the phase metrics, emit one data point per map entry in map iteration order.
			assert.NoError(t, pmetrictest.CompareMetrics(wantMetrics, emit(transformed), pmetrictest.IgnoreMetricDataPointsOrder()), "metrics differ after Transform (seed %d)", seed)
		}
	}
}

func allMetricsEnabledConfig(t *testing.T) metadata.MetricsBuilderConfig {
	cm, err := confmaptest.LoadConf(filepath.Join("internal", "metadata", "testdata", "config.yaml"))
	require.NoError(t, err)
	sub, err := cm.Sub("all_set")
	require.NoError(t, err)
	cfg := metadata.NewDefaultMetricsBuilderConfig()
	require.NoError(t, sub.Unmarshal(&cfg, confmap.WithIgnoreUnused()))
	return cfg
}
