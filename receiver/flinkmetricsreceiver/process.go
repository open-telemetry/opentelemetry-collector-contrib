// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package flinkmetricsreceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/flinkmetricsreceiver"

import (
	"math"
	"strconv"
	"strings"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/flinkmetricsreceiver/internal/metadata"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/flinkmetricsreceiver/internal/models"
)

// uninitializedWatermark is what Flink reports for a watermark gauge until the
// operator has emitted its first watermark (Long.MIN_VALUE). It's not a
// timestamp, so the receiver doesn't record it.
var uninitializedWatermark = strconv.FormatInt(math.MinInt64, 10)

func (s *flinkmetricsScraper) processJobmanagerMetrics(now pcommon.Timestamp, jobmanagerMetrics *models.JobmanagerMetrics) {
	if jobmanagerMetrics == nil {
		return
	}
	for _, metric := range jobmanagerMetrics.Metrics {
		var err error
		switch metric.ID {
		case "Status.JVM.CPU.Load":
			err = s.mb.RecordFlinkJvmCPULoadDataPoint(now, metric.Value)
		case "Status.Flink.Memory.Managed.Used":
			err = s.mb.RecordFlinkMemoryManagedUsedDataPoint(now, metric.Value)
		case "Status.Flink.Memory.Managed.Total":
			err = s.mb.RecordFlinkMemoryManagedTotalDataPoint(now, metric.Value)
		case "Status.JVM.Memory.Mapped.TotalCapacity":
			err = s.mb.RecordFlinkJvmMemoryMappedTotalCapacityDataPoint(now, metric.Value)
		case "Status.JVM.Memory.Mapped.MemoryUsed":
			err = s.mb.RecordFlinkJvmMemoryMappedUsedDataPoint(now, metric.Value)
		case "Status.JVM.CPU.Time":
			err = s.mb.RecordFlinkJvmCPUTimeDataPoint(now, metric.Value)
		case "Status.JVM.Threads.Count":
			err = s.mb.RecordFlinkJvmThreadsCountDataPoint(now, metric.Value)
		case "Status.JVM.Memory.Heap.Committed":
			err = s.mb.RecordFlinkJvmMemoryHeapCommittedDataPoint(now, metric.Value)
		case "Status.JVM.Memory.Metaspace.Committed":
			err = s.mb.RecordFlinkJvmMemoryMetaspaceCommittedDataPoint(now, metric.Value)
		case "Status.JVM.Memory.NonHeap.Max":
			err = s.mb.RecordFlinkJvmMemoryNonheapMaxDataPoint(now, metric.Value)
		case "Status.JVM.Memory.NonHeap.Committed":
			err = s.mb.RecordFlinkJvmMemoryNonheapCommittedDataPoint(now, metric.Value)
		case "Status.JVM.Memory.NonHeap.Used":
			err = s.mb.RecordFlinkJvmMemoryNonheapUsedDataPoint(now, metric.Value)
		case "Status.JVM.Memory.Metaspace.Max":
			err = s.mb.RecordFlinkJvmMemoryMetaspaceMaxDataPoint(now, metric.Value)
		case "Status.JVM.Memory.Direct.MemoryUsed":
			err = s.mb.RecordFlinkJvmMemoryDirectUsedDataPoint(now, metric.Value)
		case "Status.JVM.Memory.Direct.TotalCapacity":
			err = s.mb.RecordFlinkJvmMemoryDirectTotalCapacityDataPoint(now, metric.Value)
		case "Status.JVM.ClassLoader.ClassesLoaded":
			err = s.mb.RecordFlinkJvmClassLoaderClassesLoadedDataPoint(now, metric.Value)
		case "Status.JVM.Memory.Metaspace.Used":
			err = s.mb.RecordFlinkJvmMemoryMetaspaceUsedDataPoint(now, metric.Value)
		case "Status.JVM.Memory.Heap.Max":
			err = s.mb.RecordFlinkJvmMemoryHeapMaxDataPoint(now, metric.Value)
		case "Status.JVM.Memory.Heap.Used":
			err = s.mb.RecordFlinkJvmMemoryHeapUsedDataPoint(now, metric.Value)
		default:
			err = s.recordGarbageCollectorMetric(now, metric.ID, metric.Value)
		}
		if err != nil {
			s.settings.Logger.Debug("Failed to record Flink metric", zap.String("metric", metric.ID), zap.Error(err))
		}
	}
	rb := s.mb.NewResourceBuilder()
	rb.SetHostName(jobmanagerMetrics.Host)
	rb.SetFlinkResourceTypeJobmanager()
	s.mb.EmitForResource(metadata.WithResource(rb.Emit()))
}

// recordGarbageCollectorMetric records Status.JVM.GarbageCollector.<name>.Count
// and .Time for the collector names the receiver supports. The JobManager and
// the TaskManagers expose the same garbage collector metrics, and the names
// depend on the garbage collector the JVM uses, so both components share this.
func (s *flinkmetricsScraper) recordGarbageCollectorMetric(now pcommon.Timestamp, id, value string) error {
	rest, ok := strings.CutPrefix(id, "Status.JVM.GarbageCollector.")
	if !ok {
		return nil
	}
	collector, kind, ok := strings.Cut(rest, ".")
	if !ok {
		return nil
	}
	name, ok := metadata.MapAttributeGarbageCollectorName[collector]
	if !ok {
		return nil
	}
	switch kind {
	case "Count":
		return s.mb.RecordFlinkJvmGcCollectionsCountDataPoint(now, value, name)
	case "Time":
		return s.mb.RecordFlinkJvmGcCollectionsTimeDataPoint(now, value, name)
	}
	return nil
}

func (s *flinkmetricsScraper) processTaskmanagerMetrics(now pcommon.Timestamp, taskmanagerMetricInstances []*models.TaskmanagerMetrics) {
	for _, taskmanagerMetrics := range taskmanagerMetricInstances {
		for _, metric := range taskmanagerMetrics.Metrics {
			var err error
			switch metric.ID {
			case "Status.JVM.CPU.Load":
				err = s.mb.RecordFlinkJvmCPULoadDataPoint(now, metric.Value)
			case "Status.Flink.Memory.Managed.Used":
				err = s.mb.RecordFlinkMemoryManagedUsedDataPoint(now, metric.Value)
			case "Status.Flink.Memory.Managed.Total":
				err = s.mb.RecordFlinkMemoryManagedTotalDataPoint(now, metric.Value)
			case "Status.JVM.Memory.Mapped.TotalCapacity":
				err = s.mb.RecordFlinkJvmMemoryMappedTotalCapacityDataPoint(now, metric.Value)
			case "Status.JVM.Memory.Mapped.MemoryUsed":
				err = s.mb.RecordFlinkJvmMemoryMappedUsedDataPoint(now, metric.Value)
			case "Status.JVM.CPU.Time":
				err = s.mb.RecordFlinkJvmCPUTimeDataPoint(now, metric.Value)
			case "Status.JVM.Threads.Count":
				err = s.mb.RecordFlinkJvmThreadsCountDataPoint(now, metric.Value)
			case "Status.JVM.Memory.Heap.Committed":
				err = s.mb.RecordFlinkJvmMemoryHeapCommittedDataPoint(now, metric.Value)
			case "Status.JVM.Memory.Metaspace.Committed":
				err = s.mb.RecordFlinkJvmMemoryMetaspaceCommittedDataPoint(now, metric.Value)
			case "Status.JVM.Memory.NonHeap.Max":
				err = s.mb.RecordFlinkJvmMemoryNonheapMaxDataPoint(now, metric.Value)
			case "Status.JVM.Memory.NonHeap.Committed":
				err = s.mb.RecordFlinkJvmMemoryNonheapCommittedDataPoint(now, metric.Value)
			case "Status.JVM.Memory.NonHeap.Used":
				err = s.mb.RecordFlinkJvmMemoryNonheapUsedDataPoint(now, metric.Value)
			case "Status.JVM.Memory.Metaspace.Max":
				err = s.mb.RecordFlinkJvmMemoryMetaspaceMaxDataPoint(now, metric.Value)
			case "Status.JVM.Memory.Direct.MemoryUsed":
				err = s.mb.RecordFlinkJvmMemoryDirectUsedDataPoint(now, metric.Value)
			case "Status.JVM.Memory.Direct.TotalCapacity":
				err = s.mb.RecordFlinkJvmMemoryDirectTotalCapacityDataPoint(now, metric.Value)
			case "Status.JVM.ClassLoader.ClassesLoaded":
				err = s.mb.RecordFlinkJvmClassLoaderClassesLoadedDataPoint(now, metric.Value)
			case "Status.JVM.Memory.Metaspace.Used":
				err = s.mb.RecordFlinkJvmMemoryMetaspaceUsedDataPoint(now, metric.Value)
			case "Status.JVM.Memory.Heap.Max":
				err = s.mb.RecordFlinkJvmMemoryHeapMaxDataPoint(now, metric.Value)
			case "Status.JVM.Memory.Heap.Used":
				err = s.mb.RecordFlinkJvmMemoryHeapUsedDataPoint(now, metric.Value)
			default:
				err = s.recordGarbageCollectorMetric(now, metric.ID, metric.Value)
			}
			if err != nil {
				s.settings.Logger.Debug("Failed to record Flink metric", zap.String("metric", metric.ID), zap.Error(err))
			}
		}
		rb := s.mb.NewResourceBuilder()
		rb.SetHostName(taskmanagerMetrics.Host)
		rb.SetFlinkTaskmanagerID(taskmanagerMetrics.TaskmanagerID)
		rb.SetFlinkResourceTypeTaskmanager()
		s.mb.EmitForResource(metadata.WithResource(rb.Emit()))
	}
}

func (s *flinkmetricsScraper) processJobsMetrics(now pcommon.Timestamp, jobsMetricsInstances []*models.JobMetrics) {
	for _, jobsMetrics := range jobsMetricsInstances {
		for _, metric := range jobsMetrics.Metrics {
			var err error
			switch metric.ID {
			case "numRestarts":
				err = s.mb.RecordFlinkJobRestartCountDataPoint(now, metric.Value)
			case "restartingTimeTotal":
				err = s.mb.RecordFlinkJobRestartingTimeDataPoint(now, metric.Value)
			case "lastCheckpointSize":
				err = s.mb.RecordFlinkJobLastCheckpointSizeDataPoint(now, metric.Value)
			case "lastCheckpointDuration":
				err = s.mb.RecordFlinkJobLastCheckpointTimeDataPoint(now, metric.Value)
			case "numberOfInProgressCheckpoints":
				err = s.mb.RecordFlinkJobCheckpointInProgressDataPoint(now, metric.Value)
			case "numberOfCompletedCheckpoints":
				err = s.mb.RecordFlinkJobCheckpointCountDataPoint(now, metric.Value, metadata.AttributeCheckpointCompleted)
			case "numberOfFailedCheckpoints":
				err = s.mb.RecordFlinkJobCheckpointCountDataPoint(now, metric.Value, metadata.AttributeCheckpointFailed)
			}
			if err != nil {
				s.settings.Logger.Debug("Failed to record Flink metric", zap.String("metric", metric.ID), zap.Error(err))
			}
		}
		rb := s.mb.NewResourceBuilder()
		rb.SetHostName(jobsMetrics.Host)
		rb.SetFlinkJobID(jobsMetrics.JobID)
		rb.SetFlinkJobName(jobsMetrics.JobName)
		s.mb.EmitForResource(metadata.WithResource(rb.Emit()))
	}
}

func (s *flinkmetricsScraper) processSubtaskMetrics(now pcommon.Timestamp, subtaskMetricsInstances []*models.SubtaskMetrics) {
	for _, subtaskMetrics := range subtaskMetricsInstances {
		for _, metric := range subtaskMetrics.Metrics {
			var err error
			switch {
			// record task metrics
			case metric.ID == "numRecordsIn":
				err = s.mb.RecordFlinkTaskRecordCountDataPoint(now, metric.Value, metadata.AttributeRecordIn)
			case metric.ID == "numRecordsOut":
				err = s.mb.RecordFlinkTaskRecordCountDataPoint(now, metric.Value, metadata.AttributeRecordOut)
			case metric.ID == "numLateRecordsDropped":
				err = s.mb.RecordFlinkTaskRecordCountDataPoint(now, metric.Value, metadata.AttributeRecordDropped)
				// record operator metrics
			case strings.HasSuffix(metric.ID, ".numRecordsIn"):
				operatorName := strings.TrimSuffix(metric.ID, ".numRecordsIn")
				err = s.mb.RecordFlinkOperatorRecordCountDataPoint(now, metric.Value, operatorName, metadata.AttributeRecordIn)
			case strings.HasSuffix(metric.ID, ".numRecordsOut"):
				operatorName := strings.TrimSuffix(metric.ID, ".numRecordsOut")
				err = s.mb.RecordFlinkOperatorRecordCountDataPoint(now, metric.Value, operatorName, metadata.AttributeRecordOut)
			case strings.HasSuffix(metric.ID, ".numLateRecordsDropped"):
				operatorName := strings.TrimSuffix(metric.ID, ".numLateRecordsDropped")
				err = s.mb.RecordFlinkOperatorRecordCountDataPoint(now, metric.Value, operatorName, metadata.AttributeRecordDropped)
			case strings.HasSuffix(metric.ID, ".currentOutputWatermark"):
				if metric.Value == uninitializedWatermark {
					continue
				}
				operatorName := strings.TrimSuffix(metric.ID, ".currentOutputWatermark")
				err = s.mb.RecordFlinkOperatorWatermarkOutputDataPoint(now, metric.Value, operatorName)
			}
			if err != nil {
				s.settings.Logger.Debug("Failed to record Flink metric", zap.String("metric", metric.ID), zap.Error(err))
			}
		}
		rb := s.mb.NewResourceBuilder()
		rb.SetHostName(subtaskMetrics.Host)
		rb.SetFlinkTaskmanagerID(subtaskMetrics.TaskmanagerID)
		rb.SetFlinkJobID(subtaskMetrics.JobID)
		rb.SetFlinkJobName(subtaskMetrics.JobName)
		rb.SetFlinkTaskName(subtaskMetrics.TaskName)
		rb.SetFlinkSubtaskIndex(subtaskMetrics.SubtaskIndex)
		s.mb.EmitForResource(metadata.WithResource(rb.Emit()))
	}
}
