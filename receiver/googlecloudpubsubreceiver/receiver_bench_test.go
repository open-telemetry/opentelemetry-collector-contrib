// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package googlecloudpubsubreceiver

import (
	"fmt"
	"math/rand/v2"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
)

func BenchmarkDecompress(b *testing.B) {
	for _, count := range []int{10, 100, 1000} {
		logs := plog.NewLogs()
		records := logs.ResourceLogs().AppendEmpty().ScopeLogs().AppendEmpty().LogRecords()
		rng := rand.New(rand.NewPCG(1, 2))
		for i := range count {
			record := records.AppendEmpty()
			record.SetTimestamp(1704067200000000000 + pcommon.Timestamp(i)*1000000)
			record.Body().SetStr("completed HTTP request")
			record.Attributes().PutStr("http.request.method", "GET")
			record.Attributes().PutInt("http.response.status_code", 200)
			record.Attributes().PutStr("request.id", fmt.Sprintf("%016x", rng.Uint64()))
		}
		payload, err := (&plog.ProtoMarshaler{}).MarshalLogs(logs)
		require.NoError(b, err)
		compressed := gzipBytes(b, payload)

		b.Run(fmt.Sprintf("%d_records", count), func(b *testing.B) {
			recv := newTestReceiver(b)

			b.SetBytes(int64(len(payload)))
			b.ReportAllocs()
			for b.Loop() {
				decompressed, err := recv.decompress(compressed, gZip)
				if err != nil {
					b.Fatal(err)
				}
				if len(decompressed) != len(payload) {
					b.Fatalf("got %d bytes, want %d", len(decompressed), len(payload))
				}
			}
		})
	}
}
