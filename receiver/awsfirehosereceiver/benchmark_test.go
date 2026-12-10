// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package awsfirehosereceiver

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/receiver/receivertest"

	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/awsfirehosereceiver/internal/metadata"
)

func BenchmarkLogsConsumer_cwlogs(b *testing.B) {
	// numLogGroups is the maximum number of unique log groups
	// to use across the generated logs, using a random generator
	// with fixed seeds for repeatability.
	const numLogGroups = 10
	rng := rand.New(rand.NewPCG(1, 2))

	// numRecords is the number of records in the Firehose envelope.
	for _, numRecords := range []int{10, 100} {
		// numLogs is the number of CoudWatch log records within a Firehose record.
		for _, numLogs := range []int{1, 10} {
			b.Run(fmt.Sprintf("%dresources_%drecords_%dlogs", numLogGroups, numRecords, numLogs), func(b *testing.B) {
				config := createDefaultConfig().(*Config)
				config.ServerConfig.NetAddr.Endpoint = "localhost:0"
				r, err := createLogsReceiver(
					b.Context(),
					receivertest.NewNopSettings(metadata.Type),
					config,
					consumertest.NewNop(),
				)
				require.NoError(b, err)

				err = r.Start(b.Context(), componenttest.NewNopHost())
				require.NoError(b, err)
				b.Cleanup(func() {
					err = r.Shutdown(b.Context())
					assert.NoError(b, err)
				})

				records := make([]firehoseRecord, numRecords)
				for i := range records {
					records[i] = firehoseRecord{
						Data: base64.StdEncoding.EncodeToString(
							makeCloudWatchLogRecord(rng, numLogs, numLogGroups),
						),
					}
				}
				fr := testFirehoseRequest(testFirehoseRequestID, records)
				body, err := json.Marshal(fr)
				require.NoError(b, err)

				b.ResetTimer()
				for b.Loop() {
					req := newTestRequest(body)
					recorder := httptest.NewRecorder()
					r.(http.Handler).ServeHTTP(recorder, req)
					if recorder.Code != http.StatusOK {
						b.Fatalf("expected status code 200, got %d", recorder.Code)
					}
				}
			})
		}
	}
}

func BenchmarkMetricsConsumer_cwmetrics(b *testing.B) {
	// numStreams is the maximum number of unique metric streams
	// to use across the generated metrics, using a random generator
	// with fixed seeds for repeatability.
	const numStreams = 10
	rng := rand.New(rand.NewPCG(1, 2))

	// numRecords is the number of records in the Firehose envelope.
	for _, numRecords := range []int{10, 100} {
		// numMetrics is the number of CoudWatch metrics within a Firehose record.
		for _, numMetrics := range []int{1, 10} {
			b.Run(fmt.Sprintf("%dresources_%drecords_%dmetrics", numStreams, numRecords, numMetrics), func(b *testing.B) {
				config := createDefaultConfig().(*Config)
				config.ServerConfig.NetAddr.Endpoint = "localhost:0"
				r, err := createMetricsReceiver(
					b.Context(),
					receivertest.NewNopSettings(metadata.Type),
					config,
					consumertest.NewNop(),
				)
				require.NoError(b, err)

				err = r.Start(b.Context(), componenttest.NewNopHost())
				require.NoError(b, err)
				b.Cleanup(func() {
					err = r.Shutdown(b.Context())
					assert.NoError(b, err)
				})

				records := make([]firehoseRecord, numRecords)
				for i := range records {
					records[i] = firehoseRecord{
						Data: base64.StdEncoding.EncodeToString(
							makeCloudWatchMetricRecord(rng, numMetrics, numStreams),
						),
					}
				}

				fr := testFirehoseRequest(testFirehoseRequestID, records)
				body, err := json.Marshal(fr)
				require.NoError(b, err)

				b.ResetTimer()
				for b.Loop() {
					req := newTestRequest(body)
					recorder := httptest.NewRecorder()
					r.(http.Handler).ServeHTTP(recorder, req)
					if recorder.Code != http.StatusOK {
						b.Fatalf("expected status code 200, got %d", recorder.Code)
					}
				}
			})
		}
	}
}

func makeCloudWatchLogRecord(rng *rand.Rand, numLogs, numLogGroups int) []byte {
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	for i := range numLogs {
		group := rng.IntN(numLogGroups)
		fmt.Fprintf(w,
			`{"messageType":"DATA_MESSAGE","owner":"123","logGroup":"group_%d","logStream":"stream","logEvents":[{"id":"the_id","timestamp":1725594035523,"message":"message %d"}]}`,
			group, i,
		)
		fmt.Fprintln(w)
	}
	if err := w.Close(); err != nil {
		panic(err)
	}
	return buf.Bytes()
}

func makeCloudWatchMetricRecord(rng *rand.Rand, numMetrics, numStreams int) []byte {
	var buf bytes.Buffer
	for i := range numMetrics {
		stream := rng.IntN(numStreams)
		fmt.Fprintf(&buf,
			`{"metric_stream_name":"stream_%d","account_id":"1234567890","region":"us-east-1","namespace":"AWS/NATGateway","metric_name":"metric_%d","dimensions":{"NatGatewayId":"nat-01a4160dfb995b990"},"timestamp":1643916720000,"value":{"max":0.0,"min":0.0,"sum":0.0,"count":2.0},"unit":"Count"}`,
			stream, i,
		)
		fmt.Fprintln(&buf)
	}
	return buf.Bytes()
}

func BenchmarkServeHTTPGzipRecords(b *testing.B) {
	consumer := firehoseConsumerFunc(func(_ context.Context, next nextRecordFunc, _ map[string]string) (int, error) {
		for {
			if _, err := next(); err != nil {
				if errors.Is(err, io.EOF) {
					return http.StatusOK, nil
				}
				return http.StatusBadRequest, err
			}
		}
	})

	// numRecords is the number of records in the Firehose envelope.
	for _, numRecords := range []int{10, 100} {
		// numLogs is the number of CloudWatch log records within a Firehose record.
		for _, numLogs := range []int{10, 100, 1000} {
			rng := rand.New(rand.NewPCG(1, 2))
			records := make([]firehoseRecord, numRecords)
			for i := range records {
				records[i] = testFirehoseRecordFromBytes(makeCloudWatchLogRecord(rng, numLogs, 10))
			}
			body, err := json.Marshal(testFirehoseRequest(testFirehoseRequestID, records))
			require.NoError(b, err)

			b.Run(fmt.Sprintf("%drecords_%dlogs", numRecords, numLogs), func(b *testing.B) {
				r := testFirehoseReceiver(b, &Config{}, consumer)

				b.ReportAllocs()
				for b.Loop() {
					recorder := httptest.NewRecorder()
					r.ServeHTTP(recorder, newTestRequest(body))
					if recorder.Code != http.StatusOK {
						b.Fatalf("expected status code 200, got %d", recorder.Code)
					}
				}
			})
		}
	}
}
