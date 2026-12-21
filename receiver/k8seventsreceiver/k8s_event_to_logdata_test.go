// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package k8seventsreceiver

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.uber.org/zap"
	corev1 "k8s.io/api/core/v1"
	eventsv1 "k8s.io/api/events/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/k8seventsreceiver/internal/metadata"
)

func TestK8sEventToLogDataWithDifferentEventTypes(t *testing.T) {
	tests := []struct {
		name        string
		eventType   string
		expectedLog plog.SeverityNumber
	}{
		{
			name:        "Normal",
			eventType:   "Normal",
			expectedLog: plog.SeverityNumberInfo,
		},
		{
			name:        "Warning",
			eventType:   "Warning",
			expectedLog: plog.SeverityNumberWarn,
		},
		{
			name:        "Error",
			eventType:   "Error",
			expectedLog: plog.SeverityNumberError,
		},
		{
			name:        "Critical",
			eventType:   "Critical",
			expectedLog: plog.SeverityNumberFatal,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			k8sEvent := getEvent(test.eventType)

			ld := k8sEventToLogData(zap.NewNop(), k8sEvent, "latest")
			rl := ld.ResourceLogs().At(0)
			lr := rl.ScopeLogs().At(0)
			logRecord := lr.LogRecords().At(0)

			assert.Equal(t, test.expectedLog, logRecord.SeverityNumber())
		})
	}
}

func TestK8sEventToLogData(t *testing.T) {
	k8sEvent := getEvent("Normal")

	ld := k8sEventToLogData(zap.NewNop(), k8sEvent, "latest")
	rl := ld.ResourceLogs().At(0)
	resourceAttrs := rl.Resource().Attributes()
	lr := rl.ScopeLogs().At(0)
	attrs := lr.LogRecords().At(0).Attributes()
	assert.Equal(t, 1, ld.ResourceLogs().Len())
	assert.Equal(t, 7, resourceAttrs.Len())
	assert.Equal(t, 8, attrs.Len())

	// k8s.namespace.name describes the regarding object: resource attribute only.
	ns, ok := resourceAttrs.Get("k8s.namespace.name")
	assert.True(t, ok)
	assert.Equal(t, k8sEvent.Regarding.Namespace, ns.Str())
	_, ok = attrs.Get("k8s.namespace.name")
	assert.False(t, ok)

	// k8s.node.name was removed (it described the reporter, not the regarding object).
	_, ok = resourceAttrs.Get("k8s.node.name")
	assert.False(t, ok)
	_, ok = attrs.Get("k8s.node.name")
	assert.False(t, ok)

	// Count attribute will not be present in the LogData when Series is nil.
	k8sEvent.Series = nil
	ld = k8sEventToLogData(zap.NewNop(), k8sEvent, "latest")
	assert.Equal(t, 7, ld.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Attributes().Len())
}

func TestK8sEventToLogDataWithApiAndResourceVersion(t *testing.T) {
	k8sEvent := getEvent("Normal")

	ld := k8sEventToLogData(zap.NewNop(), k8sEvent, "latest")
	attrs := ld.ResourceLogs().At(0).Resource().Attributes()
	attr, ok := attrs.Get("k8s.object.api_version")
	assert.True(t, ok)
	assert.Equal(t, "v1", attr.AsString())

	attr, ok = attrs.Get("k8s.object.resource_version")
	assert.True(t, ok)
	assert.Empty(t, attr.AsString())

	// add ResourceVersion
	k8sEvent.Regarding.ResourceVersion = "7387066320"
	ld = k8sEventToLogData(zap.NewNop(), k8sEvent, "latest")
	attrs = ld.ResourceLogs().At(0).Resource().Attributes()
	attr, ok = attrs.Get("k8s.object.resource_version")
	assert.True(t, ok)
	assert.Equal(t, "7387066320", attr.AsString())
}

func TestExposingReportingControllerAndInstance(t *testing.T) {
	k8sEvent := getEvent("Normal")
	ld := k8sEventToLogData(zap.NewNop(), k8sEvent, "latest")
	rl := ld.ResourceLogs().At(0)
	logEntry := rl.ScopeLogs().At(0).LogRecords().At(0)

	value, ok := logEntry.Attributes().Get("k8s.event.reporting_controller")
	assert.True(t, ok)
	assert.Equal(t, "some-controller", value.Str())

	value, ok = logEntry.Attributes().Get("k8s.event.reporting_instance")
	assert.True(t, ok)
	assert.Equal(t, "some-instance", value.Str())
}

func TestReportingFallbackToDeprecatedSource(t *testing.T) {
	k8sEvent := getEvent("Normal")
	k8sEvent.ReportingController = ""
	k8sEvent.ReportingInstance = ""
	k8sEvent.DeprecatedSource = corev1.EventSource{Component: "kubelet", Host: "node-1"}

	ld := k8sEventToLogData(zap.NewNop(), k8sEvent, "latest")
	attrs := ld.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Attributes()

	value, ok := attrs.Get("k8s.event.reporting_controller")
	assert.True(t, ok)
	assert.Equal(t, "kubelet", value.Str())

	value, ok = attrs.Get("k8s.event.reporting_instance")
	assert.True(t, ok)
	assert.Equal(t, "node-1", value.Str())
}

func TestUnknownSeverity(t *testing.T) {
	k8sEvent := getEvent("Unknown")

	ld := k8sEventToLogData(zap.NewNop(), k8sEvent, "latest")
	rl := ld.ResourceLogs().At(0)
	logEntry := rl.ScopeLogs().At(0).LogRecords().At(0)

	assert.Equal(t, plog.SeverityNumberUnspecified, logEntry.SeverityNumber())
	assert.Empty(t, logEntry.SeverityText())
}

func TestScopeNameAndVersion(t *testing.T) {
	k8sEvent := getEvent("Normal")

	version := "latest"
	ld := k8sEventToLogData(zap.NewNop(), k8sEvent, version)
	rl := ld.ResourceLogs().At(0)
	sl := rl.ScopeLogs().At(0)

	assert.Equal(t, metadata.ScopeName, sl.Scope().Name())
	assert.Equal(t, version, sl.Scope().Version())
}

func TestK8sEventToLogDataLegacyRecorderFallback(t *testing.T) {
	first := time.Now().Add(-time.Hour).Truncate(time.Second)
	last := time.Now().Truncate(time.Second)

	k8sEvent := getEvent("Normal")
	k8sEvent.Series = nil
	k8sEvent.EventTime = metav1.MicroTime{}
	k8sEvent.DeprecatedFirstTimestamp = metav1.Time{Time: first}
	k8sEvent.DeprecatedLastTimestamp = metav1.Time{Time: last}
	k8sEvent.DeprecatedCount = 5

	lr := k8sEventToLogData(zap.NewNop(), k8sEvent, "latest").ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0)
	assert.Equal(t, pcommon.NewTimestampFromTime(last), lr.Timestamp())
	count, ok := lr.Attributes().Get("k8s.event.count")
	require.True(t, ok)
	assert.Equal(t, int64(5), count.Int())

	k8sEvent.DeprecatedLastTimestamp = metav1.Time{}
	lr = k8sEventToLogData(zap.NewNop(), k8sEvent, "latest").ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0)
	assert.Equal(t, pcommon.NewTimestampFromTime(first), lr.Timestamp())
}

func TestGetEventTimestamp(t *testing.T) {
	first := time.Date(2024, 1, 1, 0, 0, 1, 0, time.UTC)
	last := time.Date(2024, 1, 1, 0, 0, 2, 0, time.UTC)
	eventTime := time.Date(2024, 1, 1, 0, 0, 3, 0, time.UTC)
	seriesTime := time.Date(2024, 1, 1, 0, 0, 4, 0, time.UTC)

	tests := []struct {
		name     string
		event    *eventsv1.Event
		expected time.Time
	}{
		{
			name: "series.lastObservedTime takes precedence",
			event: &eventsv1.Event{
				Series:                   &eventsv1.EventSeries{LastObservedTime: metav1.NewMicroTime(seriesTime)},
				EventTime:                metav1.NewMicroTime(eventTime),
				DeprecatedLastTimestamp:  metav1.NewTime(last),
				DeprecatedFirstTimestamp: metav1.NewTime(first),
			},
			expected: seriesTime,
		},
		{
			name: "series with zero lastObservedTime falls back to eventTime",
			event: &eventsv1.Event{
				Series:                   &eventsv1.EventSeries{},
				EventTime:                metav1.NewMicroTime(eventTime),
				DeprecatedLastTimestamp:  metav1.NewTime(last),
				DeprecatedFirstTimestamp: metav1.NewTime(first),
			},
			expected: eventTime,
		},
		{
			name: "eventTime takes precedence over deprecatedLastTimestamp",
			event: &eventsv1.Event{
				EventTime:                metav1.NewMicroTime(eventTime),
				DeprecatedLastTimestamp:  metav1.NewTime(last),
				DeprecatedFirstTimestamp: metav1.NewTime(first),
			},
			expected: eventTime,
		},
		{
			name: "deprecatedLastTimestamp takes precedence over deprecatedFirstTimestamp",
			event: &eventsv1.Event{
				DeprecatedLastTimestamp:  metav1.NewTime(last),
				DeprecatedFirstTimestamp: metav1.NewTime(first),
			},
			expected: last,
		},
		{
			name: "deprecatedFirstTimestamp as last resort",
			event: &eventsv1.Event{
				DeprecatedFirstTimestamp: metav1.NewTime(first),
			},
			expected: first,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.True(t, tt.expected.Equal(getEventTimestamp(tt.event)))
		})
	}
}
