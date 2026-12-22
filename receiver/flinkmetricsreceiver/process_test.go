// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package flinkmetricsreceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/flinkmetricsreceiver"

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/receiver/receivertest"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/flinkmetricsreceiver/internal/metadata"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/flinkmetricsreceiver/internal/models"
)

func TestProcessJobsMetricsSkipsInvalidValue(t *testing.T) {
	core, logs := observer.New(zap.DebugLevel)
	settings := receivertest.NewNopSettings(metadata.Type)
	settings.Logger = zap.New(core)
	scraper := newflinkScraper(createDefaultConfig().(*Config), settings)

	scraper.processJobsMetrics(pcommon.NewTimestampFromTime(time.Now()), []*models.JobMetrics{{
		Metrics: models.MetricsResponse{
			{ID: "numRestarts", Value: "invalid"},
			{ID: "numRestarts", Value: "2"},
		},
	}})

	recordErrors := logs.FilterMessage("Failed to record Flink metric").All()
	require.Len(t, recordErrors, 1)
	require.Equal(t, "numRestarts", recordErrors[0].ContextMap()["metric"])
	result := scraper.mb.Emit()
	require.Equal(t, 1, result.MetricCount())
	points := result.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Sum().DataPoints()
	require.Equal(t, 1, points.Len())
	require.EqualValues(t, 2, points.At(0).IntValue())
}

func TestJobRestartingTime(t *testing.T) {
	for _, tt := range []struct {
		name      string
		enabled   bool
		input     models.MetricsResponse
		wantName  string
		wantValue int64
	}{
		{"enabled", true, models.MetricsResponse{{ID: "restartingTimeTotal", Value: "5000"}}, "flink.job.restarting.time", 5000},
		{"zero", true, models.MetricsResponse{{ID: "restartingTimeTotal", Value: "0"}}, "flink.job.restarting.time", 0},
		{"default", false, models.MetricsResponse{{ID: "restartingTimeTotal", Value: "5000"}}, "", 0},
		{"absent", true, models.MetricsResponse{{ID: "numRestarts", Value: "2"}}, "flink.job.restart.count", 2},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cfg := createDefaultConfig().(*Config)
			if tt.enabled {
				cfg.MetricsBuilderConfig.Metrics.FlinkJobRestartingTime.Enabled = true
			}
			scraper := newflinkScraper(cfg, receivertest.NewNopSettings(metadata.Type))
			scraper.processJobsMetrics(pcommon.NewTimestampFromTime(time.Now()), []*models.JobMetrics{{Metrics: tt.input}})
			result := scraper.mb.Emit()
			if tt.wantName == "" {
				require.Zero(t, result.MetricCount())
				return
			}
			require.Equal(t, 1, result.MetricCount())
			m := result.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0)
			require.Equal(t, tt.wantName, m.Name())
			require.Equal(t, pmetric.MetricTypeSum, m.Type())
			require.True(t, m.Sum().IsMonotonic())
			require.Equal(t, pmetric.AggregationTemporalityCumulative, m.Sum().AggregationTemporality())
			require.Equal(t, 1, m.Sum().DataPoints().Len())
			require.Equal(t, tt.wantValue, m.Sum().DataPoints().At(0).IntValue())
			if tt.wantName == "flink.job.restarting.time" {
				require.Equal(t, "ms", m.Unit())
			}
		})
	}
}

// TestProcessSubtaskMetricsOperatorSuffixMatch checks that operator metrics are
// matched on their exact suffix. Flink also exposes rate metrics such as
// "<operator>.numRecordsInPerSecond", which must not be recorded as the
// numRecordsIn counter even when their value parses as an integer.
func TestProcessSubtaskMetricsOperatorSuffixMatch(t *testing.T) {
	var metrics models.MetricsResponse
	require.NoError(t, json.Unmarshal([]byte(`[
		{"id": "GlobalWindowAggregate[6].numRecordsIn", "value": "10"},
		{"id": "GlobalWindowAggregate[6].numRecordsInPerSecond", "value": "7"},
		{"id": "GlobalWindowAggregate[6].numRecordsOut", "value": "5"},
		{"id": "GlobalWindowAggregate[6].numRecordsOutPerSecond", "value": "3"},
		{"id": "GlobalWindowAggregate[6].numLateRecordsDropped", "value": "2"},
		{"id": "GlobalWindowAggregate[6].currentOutputWatermark", "value": "1000"},
		{"id": "GlobalWindowAggregate[6].currentInputWatermark", "value": "900"}
	]`), &metrics))

	scraper := newflinkScraper(createDefaultConfig().(*Config), receivertest.NewNopSettings(metadata.Type))
	scraper.processSubtaskMetrics(pcommon.NewTimestampFromTime(time.Now()), []*models.SubtaskMetrics{{
		Host:          "localhost",
		TaskmanagerID: "localhost:39799-811290",
		JobName:       "job",
		TaskName:      "GlobalWindowAggregate[6] -> Calc[7] -> sink[8]: Writer",
		SubtaskIndex:  "0",
		Metrics:       metrics,
	}})

	records := map[string]int64{}
	var watermarks []int64
	rms := scraper.mb.Emit().ResourceMetrics()
	for i := 0; i < rms.Len(); i++ {
		sms := rms.At(i).ScopeMetrics()
		for j := 0; j < sms.Len(); j++ {
			ms := sms.At(j).Metrics()
			for k := 0; k < ms.Len(); k++ {
				m := ms.At(k)
				switch m.Name() {
				case "flink.operator.record.count":
					dps := m.Sum().DataPoints()
					for l := 0; l < dps.Len(); l++ {
						dp := dps.At(l)
						requireOperatorName(t, dp, "GlobalWindowAggregate[6]")
						record, ok := dp.Attributes().Get("record")
						require.True(t, ok)
						_, dup := records[record.Str()]
						require.False(t, dup, "duplicate data point for record=%s", record.Str())
						records[record.Str()] = dp.IntValue()
					}
				case "flink.operator.watermark.output":
					dps := m.Sum().DataPoints()
					for l := 0; l < dps.Len(); l++ {
						requireOperatorName(t, dps.At(l), "GlobalWindowAggregate[6]")
						watermarks = append(watermarks, dps.At(l).IntValue())
					}
				}
			}
		}
	}

	require.Equal(t, map[string]int64{"in": 10, "out": 5, "dropped": 2}, records)
	require.Equal(t, []int64{1000}, watermarks)
}

// TestProcessSubtaskMetricsUninitializedWatermark checks that the value Flink
// reports before an operator has emitted a watermark is not recorded, and that
// every other watermark is, including zero and negative event times.
func TestProcessSubtaskMetricsUninitializedWatermark(t *testing.T) {
	scraper := newflinkScraper(createDefaultConfig().(*Config), receivertest.NewNopSettings(metadata.Type))
	scraper.processSubtaskMetrics(pcommon.NewTimestampFromTime(time.Now()), []*models.SubtaskMetrics{{
		Metrics: models.MetricsResponse{
			{ID: "uninitialized.currentOutputWatermark", Value: "-9223372036854775808"},
			{ID: "before1970.currentOutputWatermark", Value: "-1000"},
			{ID: "epoch.currentOutputWatermark", Value: "0"},
			{ID: "current.currentOutputWatermark", Value: "1765843200000"},
			{ID: "finished.currentOutputWatermark", Value: "9223372036854775807"},
		},
	}})

	result := scraper.mb.Emit()
	require.Equal(t, 1, result.MetricCount())
	m := result.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0)
	require.Equal(t, "flink.operator.watermark.output", m.Name())

	got := map[string]int64{}
	for _, dp := range m.Sum().DataPoints().All() {
		name, ok := dp.Attributes().Get("name")
		require.True(t, ok)
		got[name.Str()] = dp.IntValue()
	}
	require.Equal(t, map[string]int64{
		"before1970": -1000,
		"epoch":      0,
		"current":    1765843200000,
		"finished":   9223372036854775807,
	}, got)
}

// TestProcessGarbageCollectorMetrics checks that JVM garbage collector metrics are
// recorded for both the JobManager and the TaskManagers, whichever of the
// supported collectors the JVM uses. Flink exposes the same
// Status.JVM.GarbageCollector.* metrics for both components.
func TestProcessGarbageCollectorMetrics(t *testing.T) {
	collectors := []struct {
		name  string
		names [2]string
	}{
		{name: "G1", names: [2]string{"G1_Young_Generation", "G1_Old_Generation"}},
		{name: "Parallel", names: [2]string{"PS_Scavenge", "PS_MarkSweep"}},
	}
	components := []struct {
		name    string
		process func(*flinkmetricsScraper, pcommon.Timestamp, models.MetricsResponse)
	}{
		{name: "jobmanager", process: func(s *flinkmetricsScraper, now pcommon.Timestamp, metrics models.MetricsResponse) {
			s.processJobmanagerMetrics(now, &models.JobmanagerMetrics{Host: "localhost", Metrics: metrics})
		}},
		{name: "taskmanager", process: func(s *flinkmetricsScraper, now pcommon.Timestamp, metrics models.MetricsResponse) {
			s.processTaskmanagerMetrics(now, []*models.TaskmanagerMetrics{{Host: "localhost", TaskmanagerID: "localhost:39799-811290", Metrics: metrics}})
		}},
	}

	for _, component := range components {
		for _, collector := range collectors {
			names, process := collector.names, component.process
			t.Run(component.name+"/"+collector.name, func(t *testing.T) {
				var metrics models.MetricsResponse
				require.NoError(t, json.Unmarshal([]byte(`[
					{"id": "Status.JVM.GarbageCollector.`+names[0]+`.Count", "value": "11"},
					{"id": "Status.JVM.GarbageCollector.`+names[0]+`.Time", "value": "110"},
					{"id": "Status.JVM.GarbageCollector.`+names[0]+`.TimeMsPerSecond", "value": "1"},
					{"id": "Status.JVM.GarbageCollector.`+names[1]+`.Count", "value": "22"},
					{"id": "Status.JVM.GarbageCollector.`+names[1]+`.Time", "value": "220"},
					{"id": "Status.JVM.GarbageCollector.`+names[1]+`.TimeMsPerSecond", "value": "2"},
					{"id": "Status.JVM.GarbageCollector.All.Count", "value": "33"},
					{"id": "Status.JVM.GarbageCollector.All.Time", "value": "330"}
				]`), &metrics))

				scraper := newflinkScraper(createDefaultConfig().(*Config), receivertest.NewNopSettings(metadata.Type))
				process(scraper, pcommon.NewTimestampFromTime(time.Now()), metrics)

				require.Equal(t, map[string]map[string]int64{
					"flink.jvm.gc.collections.count": {names[0]: 11, names[1]: 22},
					"flink.jvm.gc.collections.time":  {names[0]: 110, names[1]: 220},
				}, garbageCollectorDataPoints(t, scraper.mb.Emit()))
			})
		}
	}
}

// garbageCollectorDataPoints returns the flink.jvm.gc.* data points as
// metric name -> collector name -> value.
func garbageCollectorDataPoints(t *testing.T, md pmetric.Metrics) map[string]map[string]int64 {
	t.Helper()
	got := map[string]map[string]int64{}
	rms := md.ResourceMetrics()
	for i := 0; i < rms.Len(); i++ {
		sms := rms.At(i).ScopeMetrics()
		for j := 0; j < sms.Len(); j++ {
			ms := sms.At(j).Metrics()
			for k := 0; k < ms.Len(); k++ {
				m := ms.At(k)
				if m.Name() != "flink.jvm.gc.collections.count" && m.Name() != "flink.jvm.gc.collections.time" {
					continue
				}
				dps := m.Sum().DataPoints()
				for l := 0; l < dps.Len(); l++ {
					name, ok := dps.At(l).Attributes().Get("name")
					require.True(t, ok)
					if got[m.Name()] == nil {
						got[m.Name()] = map[string]int64{}
					}
					_, dup := got[m.Name()][name.Str()]
					require.False(t, dup, "duplicate %s data point for %s", m.Name(), name.Str())
					got[m.Name()][name.Str()] = dps.At(l).IntValue()
				}
			}
		}
	}
	return got
}

func requireOperatorName(t *testing.T, dp pmetric.NumberDataPoint, want string) {
	t.Helper()
	name, ok := dp.Attributes().Get("name")
	require.True(t, ok)
	require.Equal(t, want, name.Str())
}
