// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package k8sobjectsreceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/k8sobjectsreceiver"

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/featuregate"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/watch"

	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/k8sobjectsreceiver/internal/metadata"
)

func TestUnstructuredListToLogData(t *testing.T) {
	t.Parallel()

	t.Run("Test namespaced objects", func(t *testing.T) {
		objects := unstructured.UnstructuredList{
			Items: []unstructured.Unstructured{},
		}
		namespaces := []string{"ns1", "ns1", "ns2", "ns2"}
		for i, namespace := range namespaces {
			object := unstructured.Unstructured{}
			object.SetKind("Pod")
			object.SetNamespace(namespace)
			object.SetName(fmt.Sprintf("pod-%d", i))
			objects.Items = append(objects.Items, object)
		}

		config := &K8sObjectsConfig{
			gvr: &schema.GroupVersionResource{
				Group:    "",
				Version:  "v1",
				Resource: "pods",
			},
		}
		version := "0.1"
		logs := pullObjectsToLogData(&objects, time.Now(), config, version)

		assert.Equal(t, 4, logs.LogRecordCount())

		resourceLogs := logs.ResourceLogs()
		assert.Equal(t, 2, resourceLogs.Len())

		namespaces = []string{"ns1", "ns2"}
		for i, namespace := range namespaces {
			rl := resourceLogs.At(i)
			resourceAttributes := rl.Resource().Attributes()
			ns, _ := resourceAttributes.Get("k8s.namespace.name")
			assert.Equal(t, ns.AsString(), namespace)
			assert.Equal(t, 1, rl.ScopeLogs().Len())
			assert.Equal(t, 2, rl.ScopeLogs().At(0).LogRecords().Len())
		}
	})

	t.Run("Test non-namespaced objects", func(t *testing.T) {
		objects := unstructured.UnstructuredList{
			Items: []unstructured.Unstructured{},
		}
		for i := range 3 {
			object := unstructured.Unstructured{}
			object.SetKind("Node")
			object.SetName(fmt.Sprintf("node-%d", i))
			objects.Items = append(objects.Items, object)
		}

		config := &K8sObjectsConfig{
			gvr: &schema.GroupVersionResource{
				Group:    "",
				Version:  "v1",
				Resource: "nodes",
			},
		}

		version := "0.1"
		logs := pullObjectsToLogData(&objects, time.Now(), config, version)

		assert.Equal(t, 3, logs.LogRecordCount())

		resourceLogs := logs.ResourceLogs()
		assert.Equal(t, 1, resourceLogs.Len())
		rl := resourceLogs.At(0)
		resourceAttributes := rl.Resource().Attributes()
		logRecords := rl.ScopeLogs().At(0).LogRecords()
		_, ok := resourceAttributes.Get("k8s.namespace.name")
		assert.False(t, ok)
		assert.Equal(t, 1, rl.ScopeLogs().Len())
		assert.Equal(t, 3, logRecords.Len())
	})

	t.Run("Test event observed timestamp is present", func(t *testing.T) {
		config := &K8sObjectsConfig{
			gvr: &schema.GroupVersionResource{
				Group:    "",
				Version:  "v1",
				Resource: "events",
			},
		}
		event := &watch.Event{
			Type: watch.Added,
			Object: &unstructured.Unstructured{
				Object: map[string]any{
					"kind":       "Event",
					"apiVersion": "v1",
					"metadata": map[string]any{
						"name": "generic-name",
					},
				},
			},
		}

		observedAt := time.Now()
		version := "0.1"
		logs, err := watchObjectsToLogData(event, observedAt, config, version)
		assert.NoError(t, err)

		assert.Equal(t, 1, logs.LogRecordCount())

		resourceLogs := logs.ResourceLogs()
		assert.Equal(t, 1, resourceLogs.Len())
		rl := resourceLogs.At(0)
		logRecords := rl.ScopeLogs().At(0).LogRecords()
		assert.Equal(t, 1, rl.ScopeLogs().Len())
		assert.Equal(t, 1, logRecords.Len())
		assert.Positive(t, logRecords.At(0).ObservedTimestamp().AsTime().Unix())
		assert.Equal(t, logRecords.At(0).ObservedTimestamp().AsTime().Unix(), observedAt.Unix())
	})

	t.Run("Test pull and watch objects both contain k8s.namespace.name", func(t *testing.T) {
		version := "0.1"
		observedTimestamp := time.Now()
		config := &K8sObjectsConfig{
			gvr: &schema.GroupVersionResource{
				Group:    "",
				Version:  "v1",
				Resource: "events",
			},
		}
		watchedEvent := &watch.Event{
			Type: watch.Added,
			Object: &unstructured.Unstructured{
				Object: map[string]any{
					"kind":       "Event",
					"apiVersion": "v1",
					"metadata": map[string]any{
						"name":      "generic-name",
						"namespace": "my-namespace",
					},
				},
			},
		}

		pulledEvent := &unstructured.UnstructuredList{
			Items: []unstructured.Unstructured{{
				Object: map[string]any{
					"kind":       "Event",
					"apiVersion": "v1",
					"metadata": map[string]any{
						"name":      "generic-name",
						"namespace": "my-namespace",
					},
				},
			}},
		}

		logEntryFromWatchEvent, err := watchObjectsToLogData(watchedEvent, observedTimestamp, config, version)
		assert.NoError(t, err)
		assert.NotNil(t, logEntryFromWatchEvent)

		// verify the event.type, event.domain and k8s.resource.name attributes have been added

		watchEventResourceAttrs := logEntryFromWatchEvent.ResourceLogs().At(0).Resource().Attributes()
		k8sNamespace, ok := watchEventResourceAttrs.Get("k8s.namespace.name")
		assert.True(t, ok)
		assert.Equal(t,
			"my-namespace",
			k8sNamespace.Str(),
		)

		watchEvenLogRecordAttrs := logEntryFromWatchEvent.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Attributes()
		eventType, ok := watchEvenLogRecordAttrs.Get("event.name")
		assert.True(t, ok)
		assert.Equal(
			t,
			"generic-name",
			eventType.AsString(),
		)

		eventDomain, ok := watchEvenLogRecordAttrs.Get("event.domain")
		assert.True(t, ok)
		assert.Equal(
			t,
			"k8s",
			eventDomain.AsString(),
		)

		k8sResourceName, ok := watchEvenLogRecordAttrs.Get("k8s.resource.name")
		assert.True(t, ok)
		assert.Equal(
			t,
			"events",
			k8sResourceName.AsString(),
		)

		logEntryFromPulledEvent := unstructuredListToLogData(pulledEvent, observedTimestamp, config, version)
		assert.NotNil(t, logEntryFromPulledEvent)

		pullEventResourceAttrs := logEntryFromPulledEvent.ResourceLogs().At(0).Resource().Attributes()
		k8sNamespace, ok = pullEventResourceAttrs.Get("k8s.namespace.name")
		assert.True(t, ok)
		assert.Equal(
			t,
			"my-namespace",
			k8sNamespace.Str(),
		)

		pullEventLogRecordAttrs := logEntryFromPulledEvent.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Attributes()

		k8sResourceName, ok = pullEventLogRecordAttrs.Get("k8s.resource.name")
		assert.True(t, ok)
		assert.Equal(
			t,
			"events",
			k8sResourceName.AsString(),
		)
	})

	t.Run("Test pull and watch objects both scope name and version", func(t *testing.T) {
		version := "0.1"
		observedTimestamp := time.Now()
		config := &K8sObjectsConfig{
			gvr: &schema.GroupVersionResource{
				Group:    "",
				Version:  "v1",
				Resource: "events",
			},
		}
		watchedEvent := &watch.Event{
			Type: watch.Added,
			Object: &unstructured.Unstructured{
				Object: map[string]any{
					"kind":       "Event",
					"apiVersion": "v1",
					"metadata": map[string]any{
						"name":      "generic-name",
						"namespace": "my-namespace",
					},
				},
			},
		}

		pulledEvent := &unstructured.UnstructuredList{
			Items: []unstructured.Unstructured{{
				Object: map[string]any{
					"kind":       "Event",
					"apiVersion": "v1",
					"metadata": map[string]any{
						"name":      "generic-name",
						"namespace": "my-namespace",
					},
				},
			}},
		}

		logEntryFromWatchEvent, err := watchObjectsToLogData(watchedEvent, observedTimestamp, config, version)
		assert.NoError(t, err)
		assert.NotNil(t, logEntryFromWatchEvent)

		logEntryFromPulledEvent := unstructuredListToLogData(pulledEvent, observedTimestamp, config, version)
		assert.NotNil(t, logEntryFromPulledEvent)

		// verify the scope name and version
		watchEvenLogRecordScope := logEntryFromWatchEvent.ResourceLogs().At(0).ScopeLogs().At(0).Scope()
		assert.Equal(t, metadata.ScopeName, watchEvenLogRecordScope.Name())
		assert.Equal(t, version, watchEvenLogRecordScope.Version())

		pullEventLogRecordScope := logEntryFromPulledEvent.ResourceLogs().At(0).ScopeLogs().At(0).Scope()
		assert.Equal(t, metadata.ScopeName, pullEventLogRecordScope.Name())
		assert.Equal(t, version, pullEventLogRecordScope.Version())
	})
}

func TestWatchObjectsToLogDataDontEmitLegacyEventAttributes(t *testing.T) {
	config := &K8sObjectsConfig{
		gvr: &schema.GroupVersionResource{
			Group:    "events.k8s.io",
			Version:  "v1",
			Resource: "events",
		},
	}
	observedAt := time.Now()
	version := "0.1"
	event := &watch.Event{
		Type: watch.Added,
		Object: &unstructured.Unstructured{
			Object: map[string]any{
				"kind":       "Event",
				"apiVersion": "events.k8s.io/v1",
				"metadata": map[string]any{
					"name":      "web-0.18a1b2c3d4e5f607",
					"namespace": "my-namespace",
				},
			},
		},
	}

	t.Run("gate disabled emits legacy event attributes", func(t *testing.T) {
		require.False(t, metadata.ReceiverK8sObjectsDontEmitLegacyEventAttributesFeatureGate.IsEnabled())

		logs, err := watchObjectsToLogData(event, observedAt, config, version)
		require.NoError(t, err)
		require.Equal(t, 1, logs.LogRecordCount())

		record := logs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0)
		attrs := record.Attributes()

		eventDomain, ok := attrs.Get("event.domain")
		require.True(t, ok)
		assert.Equal(t, "k8s", eventDomain.AsString())

		eventName, ok := attrs.Get("event.name")
		require.True(t, ok)
		assert.Equal(t, "web-0.18a1b2c3d4e5f607", eventName.AsString())

		k8sResourceName, ok := attrs.Get("k8s.resource.name")
		require.True(t, ok)
		assert.Equal(t, "events", k8sResourceName.AsString())
		assert.Empty(t, record.EventName())
	})

	t.Run("gate enabled omits legacy event attributes", func(t *testing.T) {
		id := metadata.ReceiverK8sObjectsDontEmitLegacyEventAttributesFeatureGate.ID()
		require.NoError(t, featuregate.GlobalRegistry().Set(id, true))
		t.Cleanup(func() { _ = featuregate.GlobalRegistry().Set(id, false) })

		logs, err := watchObjectsToLogData(event, observedAt, config, version)
		require.NoError(t, err)
		require.Equal(t, 1, logs.LogRecordCount())

		rl := logs.ResourceLogs().At(0)
		k8sNamespace, ok := rl.Resource().Attributes().Get("k8s.namespace.name")
		require.True(t, ok)
		assert.Equal(t, "my-namespace", k8sNamespace.AsString())

		record := rl.ScopeLogs().At(0).LogRecords().At(0)
		attrs := record.Attributes()

		_, hasEventDomain := attrs.Get("event.domain")
		assert.False(t, hasEventDomain)
		_, hasEventName := attrs.Get("event.name")
		assert.False(t, hasEventName)
		assert.Empty(t, record.EventName())

		k8sResourceName, ok := attrs.Get("k8s.resource.name")
		require.True(t, ok)
		assert.Equal(t, "events", k8sResourceName.AsString())

		bodyMap := record.Body().Map()
		objVal, ok := bodyMap.Get("object")
		require.True(t, ok)
		metaVal, ok := objVal.Map().Get("metadata")
		require.True(t, ok)
		nameVal, ok := metaVal.Map().Get("name")
		require.True(t, ok)
		assert.Equal(t, "web-0.18a1b2c3d4e5f607", nameVal.AsString())
	})

	t.Run("gate enabled handles object without metadata", func(t *testing.T) {
		id := metadata.ReceiverK8sObjectsDontEmitLegacyEventAttributesFeatureGate.ID()
		require.NoError(t, featuregate.GlobalRegistry().Set(id, true))
		t.Cleanup(func() { _ = featuregate.GlobalRegistry().Set(id, false) })

		minimalEvent := &watch.Event{
			Type: watch.Added,
			Object: &unstructured.Unstructured{
				Object: map[string]any{
					"kind":       "Event",
					"apiVersion": "events.k8s.io/v1",
				},
			},
		}

		logs, err := watchObjectsToLogData(minimalEvent, observedAt, config, version)
		require.NoError(t, err)
		require.Equal(t, 1, logs.LogRecordCount())

		record := logs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0)
		_, hasEventDomain := record.Attributes().Get("event.domain")
		assert.False(t, hasEventDomain)
		_, hasEventName := record.Attributes().Get("event.name")
		assert.False(t, hasEventName)
		assert.Empty(t, record.EventName())
	})
}
