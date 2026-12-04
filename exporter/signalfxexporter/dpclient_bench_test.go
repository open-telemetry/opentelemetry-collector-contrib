// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package signalfxexporter

import (
	"fmt"
	"math/rand/v2"
	"testing"

	sfxpb "github.com/signalfx/com_signalfx_metrics_protobuf/model"
	"github.com/stretchr/testify/require"
)

func BenchmarkGetReader(b *testing.B) {
	metrics := []string{"cpu.utilization", "memory.utilization", "disk.utilization", "network.total"}
	gauge := sfxpb.MetricType_GAUGE

	for _, count := range []int{100, 1000, 10000} {
		rng := rand.New(rand.NewPCG(1, 2))
		dps := make([]*sfxpb.DataPoint, count)
		for i := range dps {
			value := rng.Int64N(100)
			dps[i] = &sfxpb.DataPoint{
				Metric:     metrics[i%len(metrics)],
				Timestamp:  1704067200000 + int64(i/len(metrics))*10000,
				Value:      sfxpb.Datum{IntValue: &value},
				MetricType: &gauge,
				Dimensions: []*sfxpb.Dimension{
					{Key: "host.name", Value: fmt.Sprintf("host-%03d", i%50)},
					{Key: "k8s.pod.uid", Value: fmt.Sprintf("%016x", rng.Uint64())},
				},
			}
		}
		body, err := (&sfxpb.DataPointUploadMessage{Datapoints: dps}).Marshal()
		require.NoError(b, err)

		b.Run(fmt.Sprintf("%d_datapoints", count), func(b *testing.B) {
			client := &sfxClientBase{writer: newTestGzipWriter(b)}

			b.SetBytes(int64(len(body)))
			b.ReportAllocs()
			var size int
			for b.Loop() {
				reader, _, err := client.getReader(body)
				if err != nil {
					b.Fatal(err)
				}
				if sized, ok := reader.(interface{ Len() int }); ok {
					size = sized.Len()
				}
			}
			b.ReportMetric(float64(size), "output-B/op")
		})
	}
}
