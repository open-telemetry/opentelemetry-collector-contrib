// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build e2e

package k8sobserver

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/config/configoptional"
	"go.opentelemetry.io/collector/confmap"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/receiver/otlpreceiver"
	"go.opentelemetry.io/collector/receiver/receivertest"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"

	k8stest "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/xk8stest"
)

const (
	testKubeConfig                   = "/tmp/kube-config-otelcol-e2e-testing"
	namespacedCollectorObjectsDir    = "./testdata/e2e/namespaced/collector/"
	endpointSliceCollectorObjectsDir = "./testdata/e2e/endpointslice/collector/"
	endpointSliceWorkloadObjectsDir  = "./testdata/e2e/endpointslice/workload/"
)

// getOrInsertDefault is a helper function to get or insert a default value for a configoptional.Optional type.
func getOrInsertDefault[T any](t *testing.T, opt *configoptional.Optional[T]) *T {
	if opt.HasValue() {
		return opt.Get()
	}

	empty := confmap.NewFromStringMap(map[string]any{})
	require.NoError(t, empty.Unmarshal(opt))
	val := opt.Get()
	require.NotNil(t, "Expected a default value to be set for %T", val)
	return val
}

func TestE2ENamespaced(t *testing.T) {
	k8sClient, err := k8stest.NewK8sClient(testKubeConfig)
	require.NoError(t, err)

	testID := uuid.NewString()[:8]

	f := otlpreceiver.NewFactory()
	cfg := f.CreateDefaultConfig().(*otlpreceiver.Config)
	getOrInsertDefault(t, &cfg.Protocols.GRPC).NetAddr.Endpoint = "0.0.0.0:4317"
	metricsConsumer := new(consumertest.MetricsSink)

	rcvr, err := f.CreateMetrics(context.Background(), receivertest.NewNopSettings(f.Type()), cfg, metricsConsumer)
	require.NoError(t, err, "failed creating metrics receiver")
	require.NoError(t, rcvr.Start(context.Background(), componenttest.NewNopHost()))
	defer func() {
		assert.NoError(t, rcvr.Shutdown(context.Background()))
	}()

	// startup collector in k8s cluster
	collectorObjs := k8stest.CreateCollectorObjects(t, k8sClient, testID, namespacedCollectorObjectsDir, map[string]string{}, "")

	defer func() {
		for _, obj := range collectorObjs {
			require.NoErrorf(t, k8stest.DeleteObject(k8sClient, obj), "failed to delete object %s", obj.GetName())
		}
	}()

	// verify that we eventually receive metrics by the receiver created via the receiver creator receiving the endpoint information from the k8sobserver
	require.Eventuallyf(t, func() bool {
		for _, metric := range metricsConsumer.AllMetrics() {
			for i := 0; i < metric.ResourceMetrics().Len(); i++ {
				res := metric.ResourceMetrics().At(i)
				for j := 0; j < res.ScopeMetrics().Len(); j++ {
					if res.ScopeMetrics().At(j).Scope().Name() == "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/prometheusreceiver" {
						return true
					}
				}
			}
		}
		return false
	}, 1*time.Minute, 1*time.Second,
		"Timeout: failed to receive metrics in 1 minute")
}

func TestE2EEndpointSlice(t *testing.T) {
	k8sClient, err := k8stest.NewK8sClient(testKubeConfig)
	require.NoError(t, err)

	testID := uuid.NewString()[:8]

	f := otlpreceiver.NewFactory()
	cfg := f.CreateDefaultConfig().(*otlpreceiver.Config)
	getOrInsertDefault(t, &cfg.Protocols.GRPC).NetAddr.Endpoint = "0.0.0.0:4317"
	metricsConsumer := new(consumertest.MetricsSink)

	rcvr, err := f.CreateMetrics(t.Context(), receivertest.NewNopSettings(f.Type()), cfg, metricsConsumer)
	require.NoError(t, err, "failed creating metrics receiver")
	require.NoError(t, rcvr.Start(t.Context(), componenttest.NewNopHost()))
	defer func() {
		assert.NoError(t, rcvr.Shutdown(context.Background()))
	}()

	files, err := os.ReadDir(endpointSliceWorkloadObjectsDir)
	require.NoError(t, err)
	for _, file := range files {
		if file.IsDir() {
			continue
		}
		manifest, readErr := os.ReadFile(filepath.Join(endpointSliceWorkloadObjectsDir, file.Name()))
		require.NoError(t, readErr)
		obj, createErr := k8stest.CreateObject(k8sClient, manifest)
		require.NoErrorf(t, createErr, "creating %s", file.Name())
		t.Cleanup(func() {
			assert.NoErrorf(t, k8stest.DeleteObject(k8sClient, obj), "deleting %s", obj.GetName())
		})
	}

	collectorObjs := k8stest.CreateCollectorObjects(t, k8sClient, testID, endpointSliceCollectorObjectsDir, map[string]string{}, "")
	defer func() {
		assert.NoError(t, k8stest.DeleteObjects(k8sClient, collectorObjs))
	}()

	// Verify we scrape at least 2 distinct backend pods via EndpointSlice discovery.
	require.Eventuallyf(t, func() bool {
		return len(distinctEndpointSlicePodUIDs(metricsConsumer, "endpointslice-workload")) >= 2
	}, 2*time.Minute, 1*time.Second,
		"Timeout: expected metrics from at least 2 distinct workload pod UIDs")

	// Scale the workload Deployment down from 2 replicas to 1 and verify the removed backend stops being scraped.
	deployGVR := schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}
	_, err = k8sClient.DynamicClient.Resource(deployGVR).Namespace("default").Patch(
		t.Context(),
		"endpointslice-workload",
		types.MergePatchType,
		[]byte(`{"spec":{"replicas":1}}`),
		metav1.PatchOptions{},
	)
	require.NoError(t, err, "failed to scale workload deployment down to 1 replica")

	var survivingPodUID string
	podGVR := schema.GroupVersionResource{Version: "v1", Resource: "pods"}
	require.Eventuallyf(t, func() bool {
		pods, listErr := k8sClient.DynamicClient.Resource(podGVR).Namespace("default").List(
			t.Context(),
			metav1.ListOptions{LabelSelector: "app=endpointslice-workload"},
		)
		if listErr != nil || len(pods.Items) != 1 {
			return false
		}
		survivingPodUID = string(pods.Items[0].GetUID())
		return survivingPodUID != ""
	}, 2*time.Minute, 1*time.Second,
		"Timeout: expected workload deployment to scale down to 1 pod")

	// Wait for the observer to drop the removed endpoint, then verify only the surviving backend pod UID is scraped over a full scrape interval.
	expectedUIDs := map[string]struct{}{survivingPodUID: {}}
	require.Eventuallyf(t, func() bool {
		metricsConsumer.Reset()
		select {
		case <-t.Context().Done():
			return false
		case <-time.After(7 * time.Second):
		}
		return maps.Equal(expectedUIDs, distinctEndpointSlicePodUIDs(metricsConsumer, "endpointslice-workload"))
	}, 1*time.Minute, 1*time.Second,
		"Timeout: expected only surviving workload pod UID %s after scaling down", survivingPodUID)
}

func distinctEndpointSlicePodUIDs(sink *consumertest.MetricsSink, serviceName string) map[string]struct{} {
	uids := make(map[string]struct{})
	for _, md := range sink.AllMetrics() {
		for i := 0; i < md.ResourceMetrics().Len(); i++ {
			rm := md.ResourceMetrics().At(i)
			attrs := rm.Resource().Attributes()
			if svc, ok := attrs.Get("k8s.service.name"); !ok || svc.AsString() != serviceName {
				continue
			}
			if podUID, ok := attrs.Get("k8s.pod.uid"); ok && podUID.AsString() != "" {
				uids[podUID.AsString()] = struct{}{}
			}
		}
	}
	return uids
}
