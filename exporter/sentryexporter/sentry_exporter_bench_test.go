// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package sentryexporter

import (
	"fmt"
	"math/rand/v2"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.uber.org/zap"
)

func BenchmarkSendOTLPData(b *testing.B) {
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

		b.Run(fmt.Sprintf("%d_records", count), func(b *testing.B) {
			var size int64
			state := newTestEndpointState(b, roundTripFunc(func(req *http.Request) (*http.Response, error) {
				size = req.ContentLength
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: http.NoBody}, nil
			}))
			logger := zap.NewNop()

			b.SetBytes(int64(len(payload)))
			b.ReportAllocs()
			for b.Loop() {
				if err := state.sendOTLPData(b.Context(), logger, "dsn", dataCategoryLog, "http://localhost/logs", payload, "auth"); err != nil {
					b.Fatal(err)
				}
			}
			b.ReportMetric(float64(size), "output-B/op")
		})
	}
}
