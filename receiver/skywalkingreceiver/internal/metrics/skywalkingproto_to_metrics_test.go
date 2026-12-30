// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package metrics

import (
	"maps"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	common "skywalking.apache.org/repo/goapi/collect/common/v3"
	agent "skywalking.apache.org/repo/goapi/collect/language/agent/v3"
)

// emptyDataPoints are the metrics always emitted for a non-nil JVMMetric,
// with zero data points when the corresponding proto list is empty.
var emptyDataPoints = map[string]int{
	gcCountMetricName:       0,
	gcDurationMetricName:    0,
	MemoryPoolInitName:      0,
	MemoryPoolMaxName:       0,
	MemoryPoolUsedName:      0,
	MemoryPoolCommittedName: 0,
}

func TestSwMetricsToMetrics(t *testing.T) {
	thread := &agent.Thread{
		LiveCount:                    10,
		DaemonCount:                  2,
		PeakCount:                    12,
		RunnableStateThreadCount:     3,
		BlockedStateThreadCount:      1,
		WaitingStateThreadCount:      4,
		TimedWaitingStateThreadCount: 5,
	}
	cpu := &common.CPU{UsagePercent: 0.5}
	gc := &agent.GC{Phase: agent.GCPhase_OLD, Count: 7, Time: 100}
	memoryPool := &agent.MemoryPool{
		Type:      agent.PoolType_OLDGEN_USAGE,
		Init:      1,
		Max:       2,
		Used:      3,
		Committed: 4,
	}

	tests := []struct {
		name string
		// jvmMetric is appended to the collection; nil tests a nil entry.
		jvmMetric *agent.JVMMetric
		// wantDataPoints maps expected metric name to expected data point count.
		wantDataPoints map[string]int
	}{
		{
			name:           "nil jvm metric",
			jvmMetric:      nil,
			wantDataPoints: map[string]int{},
		},
		{
			name: "missing thread and cpu",
			jvmMetric: &agent.JVMMetric{
				Time:       1,
				Gc:         []*agent.GC{gc},
				MemoryPool: []*agent.MemoryPool{memoryPool},
			},
			wantDataPoints: map[string]int{
				gcCountMetricName:       1,
				gcDurationMetricName:    1,
				MemoryPoolInitName:      1,
				MemoryPoolMaxName:       1,
				MemoryPoolUsedName:      1,
				MemoryPoolCommittedName: 1,
			},
		},
		{
			name: "missing thread",
			jvmMetric: &agent.JVMMetric{
				Time: 1,
				Cpu:  cpu,
			},
			wantDataPoints: withDataPoints(map[string]int{CPUUtilizationName: 1}),
		},
		{
			name: "missing cpu",
			jvmMetric: &agent.JVMMetric{
				Time:   1,
				Thread: thread,
			},
			wantDataPoints: withDataPoints(map[string]int{ThreadCountName: 7}),
		},
		{
			name: "thread and cpu present",
			jvmMetric: &agent.JVMMetric{
				Time:   1,
				Thread: thread,
				Cpu:    cpu,
			},
			wantDataPoints: withDataPoints(map[string]int{ThreadCountName: 7, CPUUtilizationName: 1}),
		},
		{
			name: "all fields present",
			jvmMetric: &agent.JVMMetric{
				Time:       1,
				Gc:         []*agent.GC{gc},
				MemoryPool: []*agent.MemoryPool{memoryPool},
				Thread:     thread,
				Cpu:        cpu,
			},
			wantDataPoints: map[string]int{
				gcCountMetricName:       1,
				gcDurationMetricName:    1,
				MemoryPoolInitName:      1,
				MemoryPoolMaxName:       1,
				MemoryPoolUsedName:      1,
				MemoryPoolCommittedName: 1,
				ThreadCountName:         7,
				CPUUtilizationName:      1,
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			collection := &agent.JVMMetricCollection{
				Service:         "svc",
				ServiceInstance: "inst",
				Metrics:         []*agent.JVMMetric{tt.jvmMetric},
			}
			md := SwMetricsToMetrics(collection)
			require.Equal(t, 1, md.ResourceMetrics().Len())
			sm := md.ResourceMetrics().At(0).ScopeMetrics().At(0)

			got := map[string]int{}
			for i := range sm.Metrics().Len() {
				m := sm.Metrics().At(i)
				got[m.Name()] = m.Gauge().DataPoints().Len()
			}
			assert.Equal(t, tt.wantDataPoints, got)
		})
	}
}

func withDataPoints(extra map[string]int) map[string]int {
	out := maps.Clone(emptyDataPoints)
	maps.Copy(out, extra)
	return out
}
