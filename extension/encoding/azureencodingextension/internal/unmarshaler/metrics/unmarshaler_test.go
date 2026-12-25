// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package metrics

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/golden"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/pdatatest/pmetrictest"
)

const testFilesDirectory = "testdata"

var testBuildInfo = component.BuildInfo{
	Version: "test-version",
}

// Samples are taken from:
// https://learn.microsoft.com/en-us/azure/azure-monitor/platform/stream-monitoring-data-event-hubs#data-formats for Diagnostic Settings
// https://learn.microsoft.com/en-us/azure/azure-monitor/data-collection/data-collection-metrics?tabs=event-hubs#event-hubs-2 for DCRs

func TestResourceMetricsUnmarshaler_UnmarshalMetrics_Golden(t *testing.T) {
	t.Parallel()

	testFiles, err := filepath.Glob(filepath.Join(testFilesDirectory, "*.json"))
	require.NoError(t, err)

	for _, testFile := range testFiles {
		testName := strings.TrimSuffix(filepath.Base(testFile), ".json")

		t.Run(testName, func(t *testing.T) {
			t.Parallel()

			observedZapCore, observedLogs := observer.New(zap.WarnLevel)
			unmarshaler := NewAzureResourceMetricsUnmarshaler(
				testBuildInfo,
				zap.New(observedZapCore),
				MetricsConfig{},
			)

			data, err := os.ReadFile(testFile)
			require.NoError(t, err)

			metrics, err := unmarshaler.UnmarshalMetrics(data)
			require.NoError(t, err)

			require.Equal(t, 0, observedLogs.Len(), "Unexpected error/warn logs: %+v", observedLogs.All())

			expectedMetrics, err := golden.ReadMetrics(filepath.Join(testFilesDirectory, fmt.Sprintf("%s_expected.yaml", testName)))
			require.NoError(t, err)

			compareOptions := []pmetrictest.CompareMetricsOption{
				pmetrictest.IgnoreResourceMetricsOrder(),
				pmetrictest.IgnoreMetricsOrder(),
			}
			require.NoError(t, pmetrictest.CompareMetrics(expectedMetrics, metrics, compareOptions...))
		})
	}
}

func TestResourceMetricsUnmarshaler_UnmarshalMetrics(t *testing.T) {
	t.Parallel()

	t.Run("Empty Records", func(t *testing.T) {
		t.Parallel()
		unmarshaler := NewAzureResourceMetricsUnmarshaler(
			component.BuildInfo{Version: "test-version"},
			zap.NewNop(),
			MetricsConfig{},
		)
		data := []byte(`{"records": []}`)
		metrics, err := unmarshaler.UnmarshalMetrics(data)
		require.NoError(t, err)
		require.Equal(t, 0, metrics.ResourceMetrics().Len())
	})

	t.Run("Invalid JSON", func(t *testing.T) {
		t.Parallel()
		unmarshaler := NewAzureResourceMetricsUnmarshaler(
			component.BuildInfo{Version: "test-version"},
			zap.NewNop(),
			MetricsConfig{},
		)
		data := []byte(`{invalid-json}`)
		_, err := unmarshaler.UnmarshalMetrics(data)
		require.ErrorContains(t, err, "unable to detect JSON format from input:")
	})

	t.Run("Invalid Timestamp", func(t *testing.T) {
		t.Parallel()
		observedZapCore, observedLogs := observer.New(zap.WarnLevel)

		unmarshaler := NewAzureResourceMetricsUnmarshaler(
			component.BuildInfo{Version: "test-version"},
			zap.New(observedZapCore),
			MetricsConfig{},
		)
		data := []byte(`{
			"records": [{
				"count": 2,
				"total": 0.217,
				"minimum": 0.042,
				"maximum": 0.175,
				"average": 0.1085,
				"resourceId": "/SUBSCRIPTIONS/AAAA0A0A-BB1B-CC2C-DD3D-EEEEEE4E4E4E/RESOURCEGROUPS/RG-001/PROVIDERS/MICROSOFT.WEB/SITES/SCALEABLEWEBAPP1",
				"time": "invalid-timestamp",
				"metricName": "CpuTime",
				"timeGrain": "PT1M"
			}]
		}`)

		metrics, err := unmarshaler.UnmarshalMetrics(data)
		require.NoError(t, err)
		require.Equal(t, 1, observedLogs.FilterMessage("Unable to parse timestamp from Azure Metric").Len())
		require.Equal(t, 0, metrics.ResourceMetrics().Len())
	})

	t.Run("Invalid TimeGrain", func(t *testing.T) {
		t.Parallel()
		observedZapCore, observedLogs := observer.New(zap.WarnLevel)

		unmarshaler := NewAzureResourceMetricsUnmarshaler(
			component.BuildInfo{Version: "test-version"},
			zap.New(observedZapCore),
			MetricsConfig{},
		)
		data := []byte(`{
			"records": [{
				"count": 2,
				"total": 0.217,
				"minimum": 0.042,
				"maximum": 0.175,
				"average": 0.1085,
				"resourceId": "/SUBSCRIPTIONS/AAAA0A0A-BB1B-CC2C-DD3D-EEEEEE4E4E4E/RESOURCEGROUPS/RG-001/PROVIDERS/MICROSOFT.WEB/SITES/SCALEABLEWEBAPP1",
				"time": "2023-04-18T09:03:00.0000000Z",
				"metricName": "CpuTime",
				"timeGrain": "PTZ"
			}]
		}`)

		metrics, err := unmarshaler.UnmarshalMetrics(data)
		require.NoError(t, err)
		require.Equal(t, 1, observedLogs.FilterMessage("Unhandled Time Grain").Len())
		require.Equal(t, 0, metrics.ResourceMetrics().Len())
	})

	t.Run("Empty ResourceID", func(t *testing.T) {
		t.Parallel()
		observedZapCore, observedLogs := observer.New(zap.WarnLevel)

		unmarshaler := NewAzureResourceMetricsUnmarshaler(
			component.BuildInfo{Version: "test-version"},
			zap.New(observedZapCore),
			MetricsConfig{},
		)
		data := []byte(`{
			"records": [{
				"count": 2,
				"total": 0.217,
				"minimum": 0.042,
				"maximum": 0.175,
				"average": 0.1085,
				"time": "2023-04-18T09:03:00.0000000Z",
				"metricName": "CpuTime",
				"timeGrain": "PT1M"
			}]
		}`)

		metrics, err := unmarshaler.UnmarshalMetrics(data)
		require.NoError(t, err)
		require.Equal(t, 1, observedLogs.FilterMessage("No ResourceID set on Metrics record").Len())
		require.Equal(t, 1, metrics.ResourceMetrics().Len())
	})

	t.Run("Azure BlobStorage format", func(t *testing.T) {
		t.Parallel()
		unmarshaler := NewAzureResourceMetricsUnmarshaler(
			component.BuildInfo{Version: "test-version"},
			zap.NewNop(),
			MetricsConfig{},
		)
		data := []byte(`[{
			"count": 2,
			"total": 0.217,
			"minimum": 0.042,
			"maximum": 0.175,
			"average": 0.1085,
			"time": "2023-04-18T09:03:00.0000000Z",
			"metricName": "CpuTime",
			"timeGrain": "PT1M",
			"resourceId": "/SUBSCRIPTIONS/AAAA0A0A-BB1B-CC2C-DD3D-EEEEEE4E4E4E/RESOURCEGROUPS/RG-001/PROVIDERS/MICROSOFT.WEB/SITES/SCALEABLEWEBAPP1"
		}]`)

		metrics, err := unmarshaler.UnmarshalMetrics(data)
		require.NoError(t, err)
		require.Equal(t, 1, metrics.ResourceMetrics().Len())
	})
}

func TestResourceMetricsUnmarshaler_MissingAggregates(t *testing.T) {
	t.Parallel()

	unmarshaler := NewAzureResourceMetricsUnmarshaler(
		component.BuildInfo{Version: "test-version"},
		zap.NewNop(),
		MetricsConfig{},
	)

	// Standard Load Balancer diagnostic settings export total and count but no
	// minimum/maximum aggregates; the unmarshaler must not fabricate 0-valued
	// series for them, while an aggregate explicitly present as 0 is kept.
	data := []byte(`{"records":[
	{
	  "count":23,
	  "total":12292.1382,
	  "resourceId":"/SUBSCRIPTIONS/00000000-0000-0000-0000-000000000000/RESOURCEGROUPS/RG/PROVIDERS/MICROSOFT.NETWORK/LOADBALANCERS/LB",
	  "time":"2025-07-14T12:45:00.0000000Z",
	  "metricName":"bytecount",
	  "timeGrain":"PT1M"
	},
	{
	  "count":2,
	  "total":10,
	  "minimum":0,
	  "maximum":8,
	  "average":5,
	  "resourceId":"/SUBSCRIPTIONS/00000000-0000-0000-0000-000000000000/RESOURCEGROUPS/RG/PROVIDERS/MICROSOFT.NETWORK/LOADBALANCERS/LB",
	  "time":"2025-07-14T12:45:00.0000000Z",
	  "metricName":"withzeros",
	  "timeGrain":"PT1M"
	}
	]}`)

	metrics, err := unmarshaler.UnmarshalMetrics(data)
	require.NoError(t, err)
	require.Equal(t, 7, metrics.MetricCount())

	names := map[string]bool{}
	values := map[string]float64{}
	ms := metrics.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics()
	for i := 0; i < ms.Len(); i++ {
		names[ms.At(i).Name()] = true
		values[ms.At(i).Name()] = ms.At(i).Gauge().DataPoints().At(0).DoubleValue()
	}

	require.Equal(t, map[string]bool{
		"bytecount_total":   true,
		"bytecount_count":   true,
		"withzeros_total":   true,
		"withzeros_count":   true,
		"withzeros_minimum": true,
		"withzeros_maximum": true,
		"withzeros_average": true,
	}, names)
	require.Equal(t, 0.0, values["withzeros_minimum"])
}

func TestUnmarshalMetricsNDJSONLongLine(t *testing.T) {
	u := NewAzureResourceMetricsUnmarshaler(component.BuildInfo{Version: "test-version"}, zap.NewNop(), MetricsConfig{})
	record := `{"count":2,"total":0.217,"minimum":0.042,"maximum":0.175,"average":0.1085,"resourceId":"/SUBSCRIPTIONS/S/RESOURCEGROUPS/RG/PROVIDERS/MICROSOFT.WEB/SITES/APP","time":"2023-04-18T09:03:00.0000000Z","metricName":"CpuTime","timeGrain":"PT1M"}`
	padded := `{"pad":"` + strings.Repeat("a", 100<<10) + `",` + record[1:]

	plain, err := u.UnmarshalMetrics([]byte(record + "\n" + record + "\r\n" + record))
	require.NoError(t, err)
	require.Positive(t, plain.DataPointCount())
	withLongLine, err := u.UnmarshalMetrics([]byte(record + "\n" + padded + "\r\n" + record))
	require.NoError(t, err)
	require.Equal(t, plain.DataPointCount(), withLongLine.DataPointCount())
}
