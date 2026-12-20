// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package prometheusremotewriteexporter // import "github.com/open-telemetry/opentelemetry-collector-contrib/exporter/prometheusremotewriteexporter"

import (
	"time"

	"github.com/prometheus/prometheus/prompb"
	writev2 "github.com/prometheus/prometheus/prompb/io/prometheus/write/v2"
)

// Keep only the timestamp and count while retrying a compressed request.
// A request without samples or histograms (e.g. metadata) never expires.
type requestSamples struct {
	newest int64
	count  int
}

func (s *requestSamples) add(timestamp int64) {
	if s.count == 0 || timestamp > s.newest {
		s.newest = timestamp
	}
	s.count++
}

func (s requestSamples) expired(limit time.Duration) bool {
	return limit > 0 && s.count > 0 && time.Since(time.UnixMilli(s.newest)) > limit
}

func samplesV1(req *prompb.WriteRequest) requestSamples {
	var s requestSamples
	for i := range req.Timeseries {
		ts := &req.Timeseries[i]
		for j := range ts.Samples {
			s.add(ts.Samples[j].Timestamp)
		}
		for j := range ts.Histograms {
			s.add(ts.Histograms[j].Timestamp)
		}
	}
	return s
}

func samplesV2(req *writev2.Request) requestSamples {
	var s requestSamples
	for i := range req.Timeseries {
		ts := &req.Timeseries[i]
		for j := range ts.Samples {
			s.add(ts.Samples[j].Timestamp)
		}
		for j := range ts.Histograms {
			s.add(ts.Histograms[j].Timestamp)
		}
	}
	return s
}
