// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package simpleprometheusreceiver

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alecthomas/units"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/receiver/receivertest"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/simpleprometheusreceiver/internal/metadata"
)

// The prometheus receiver re-marshals its config through YAML on start, so the
// limits must survive that round trip.
func TestGetPrometheusConfigLimits(t *testing.T) {
	tests := []struct {
		name          string
		bodySizeLimit units.Base2Bytes
		sampleLimit   uint
	}{
		{
			name: "unset",
		},
		{
			name:          "set",
			bodySizeLimit: 10 * units.MiB,
			sampleLimit:   5000,
		},
		{
			name:          "body_size_limit not a multiple of a unit",
			bodySizeLimit: units.MiB + 1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := createDefaultConfig().(*Config)
			cfg.BodySizeLimit = tt.bodySizeLimit
			cfg.SampleLimit = tt.sampleLimit

			got, err := getPrometheusConfig(cfg, zap.NewNop())
			require.NoError(t, err)
			require.NoError(t, got.PrometheusConfig.Reload())
			require.Len(t, got.PrometheusConfig.ScrapeConfigs, 1)
			sc := got.PrometheusConfig.ScrapeConfigs[0]
			assert.Equal(t, tt.bodySizeLimit, sc.BodySizeLimit)
			assert.Equal(t, tt.sampleLimit, sc.SampleLimit)
		})
	}
}

func TestScrapeLimits(t *testing.T) {
	// 100 samples, about 3 KiB uncompressed, served gzip-compressed.
	var body strings.Builder
	for i := range 99 {
		fmt.Fprintf(&body, "test_padding_%03d 1\n", i)
	}
	body.WriteString("test_marker 1\n")
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	_, err := zw.Write([]byte(body.String()))
	require.NoError(t, err)
	require.NoError(t, zw.Close())
	require.Less(t, gz.Len(), 1024, "the compressed body must be under the body_size_limit used below")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		w.Header().Set("Content-Encoding", "gzip")
		_, _ = w.Write(gz.Bytes())
	}))
	t.Cleanup(srv.Close)

	tests := []struct {
		name          string
		bodySizeLimit units.Base2Bytes
		sampleLimit   uint
		wantIngested  bool
	}{
		{
			name:         "no limits",
			wantIngested: true,
		},
		{
			name:          "uncompressed body under body_size_limit",
			bodySizeLimit: 64 * units.KiB,
			wantIngested:  true,
		},
		{
			name:          "uncompressed body over body_size_limit",
			bodySizeLimit: units.KiB,
		},
		{
			name:         "samples under sample_limit",
			sampleLimit:  100,
			wantIngested: true,
		},
		{
			name:        "samples over sample_limit",
			sampleLimit: 10,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// The scrape manager applies the target after its discovery reload
			// interval of 5s, so run the cases in parallel.
			t.Parallel()
			cfg := createDefaultConfig().(*Config)
			cfg.ClientConfig.Endpoint = strings.TrimPrefix(srv.URL, "http://")
			cfg.CollectionInterval = 100 * time.Millisecond
			cfg.BodySizeLimit = tt.bodySizeLimit
			cfg.SampleLimit = tt.sampleLimit

			sink := new(consumertest.MetricsSink)
			r, err := NewFactory().CreateMetrics(t.Context(), receivertest.NewNopSettings(metadata.Type), cfg, sink)
			require.NoError(t, err)
			require.NoError(t, r.Start(t.Context(), componenttest.NewNopHost()))
			defer func() { require.NoError(t, r.Shutdown(t.Context())) }()

			var up float64
			require.Eventually(t, func() bool {
				var ok bool
				up, ok = gaugeValue(sink.AllMetrics(), "up")
				return ok
			}, 10*time.Second, 50*time.Millisecond, "no scrape was reported")

			if tt.wantIngested {
				assert.Equal(t, 1.0, up)
				assert.Eventually(t, func() bool {
					_, ok := gaugeValue(sink.AllMetrics(), "test_marker")
					return ok
				}, 10*time.Second, 50*time.Millisecond, "target metrics must be ingested")
				return
			}
			assert.Equal(t, 0.0, up)
			_, ingested := gaugeValue(sink.AllMetrics(), "test_marker")
			assert.False(t, ingested, "target metrics must not be ingested")
		})
	}
}

// gaugeValue returns the value of the first data point of the named gauge.
func gaugeValue(mds []pmetric.Metrics, name string) (float64, bool) {
	for _, md := range mds {
		for i := 0; i < md.ResourceMetrics().Len(); i++ {
			sms := md.ResourceMetrics().At(i).ScopeMetrics()
			for j := 0; j < sms.Len(); j++ {
				ms := sms.At(j).Metrics()
				for k := 0; k < ms.Len(); k++ {
					m := ms.At(k)
					if m.Name() == name && m.Type() == pmetric.MetricTypeGauge && m.Gauge().DataPoints().Len() > 0 {
						return m.Gauge().DataPoints().At(0).DoubleValue(), true
					}
				}
			}
		}
	}
	return 0, false
}
