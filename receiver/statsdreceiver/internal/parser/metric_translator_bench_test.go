// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package parser

import (
	"fmt"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"

	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/statsdreceiver/protocol"
)

func newBenchMetric(numTags int) statsDMetric {
	attrs := make([]attribute.KeyValue, numTags)
	for i := range numTags {
		attrs[i] = attribute.String(fmt.Sprintf("key%d", i), fmt.Sprintf("val%d", i))
	}
	return statsDMetric{
		description: statsDMetricDescription{
			name:  "test.metric",
			attrs: attribute.NewSet(attrs...),
		},
		asFloat: 1,
	}
}

func BenchmarkBuildCounterMetric(b *testing.B) {
	for _, numTags := range []int{0, 4, 12, 20} {
		m := newBenchMetric(numTags)
		b.Run(fmt.Sprintf("tags%d", numTags), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				_ = buildCounterMetric(m, true, protocol.CounterTypeInt)
			}
		})
	}
}

func BenchmarkBuildGaugeMetric(b *testing.B) {
	now := time.Now()
	for _, numTags := range []int{0, 4, 12, 20} {
		m := newBenchMetric(numTags)
		b.Run(fmt.Sprintf("tags%d", numTags), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				_ = buildGaugeMetric(m, now)
			}
		})
	}
}
