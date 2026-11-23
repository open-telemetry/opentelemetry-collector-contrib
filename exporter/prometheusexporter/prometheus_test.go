// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package prometheusexporter

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	io_prometheus_client "github.com/prometheus/client_model/go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/config/confighttp"
	"go.opentelemetry.io/collector/config/confignet"
	"go.opentelemetry.io/collector/config/configoptional"
	"go.opentelemetry.io/collector/config/configtls"
	"go.opentelemetry.io/collector/exporter/exportertest"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/prometheusexporter/internal/metadata"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/common/testutil"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/coreinternal/testdata"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/resourcetotelemetry"
)

func TestPrometheusExporter(t *testing.T) {
	tests := []struct {
		config       func() *Config
		wantErr      string
		wantStartErr string
	}{
		{
			config: func() *Config {
				serverConfig := confighttp.NewDefaultServerConfig()
				serverConfig.NetAddr = confignet.AddrConfig{
					Transport: "tcp",
					Endpoint:  testutil.GetAvailableLocalAddress(t),
				}
				return &Config{
					Namespace: "test",
					ConstLabels: map[string]string{
						"foo0":  "bar0",
						"code0": "one0",
					},
					ServerConfig:     serverConfig,
					SendTimestamps:   false,
					MetricExpiration: 60 * time.Second,
				}
			},
		},
		{
			config: func() *Config {
				serverConfig := confighttp.NewDefaultServerConfig()
				serverConfig.NetAddr = confignet.AddrConfig{
					Transport: "tcp",
					Endpoint:  "localhost:88999",
				}
				return &Config{
					ServerConfig: serverConfig,
				}
			},
			wantStartErr: "listen tcp: address 88999: invalid port",
		},
		{
			config:  func() *Config { return &Config{} },
			wantErr: "expecting a non-blank address to run the Prometheus metrics handler",
		},
	}

	factory := NewFactory()
	set := exportertest.NewNopSettings(metadata.Type)
	for _, tt := range tests {
		// Run it a few times to ensure that shutdowns exit cleanly.
		for range 3 {
			cfg := tt.config()
			exp, err := factory.CreateMetrics(t.Context(), set, cfg)

			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Equal(t, tt.wantErr, err.Error())
				continue
			}
			require.NoError(t, err)

			assert.NotNil(t, exp)
			err = exp.Start(t.Context(), componenttest.NewNopHost())

			if tt.wantStartErr != "" {
				require.Error(t, err)
				assert.Equal(t, tt.wantStartErr, err.Error())
			} else {
				require.NoError(t, err)
			}

			require.NoError(t, exp.Shutdown(t.Context()))
		}
	}
}

func TestPrometheusExporter_WithTLS(t *testing.T) {
	addr := testutil.GetAvailableLocalAddress(t)
	serverConfig := confighttp.NewDefaultServerConfig()
	serverConfig.NetAddr = confignet.AddrConfig{
		Transport: "tcp",
		Endpoint:  addr,
	}
	serverConfig.TLS = configoptional.Some(configtls.ServerConfig{
		Config: configtls.Config{
			CertFile: "./testdata/certs/server.crt",
			KeyFile:  "./testdata/certs/server.key",
		},
		ClientCAFile: "./testdata/certs/ca.crt",
	})
	cfg := &Config{
		Namespace: "test",
		ConstLabels: map[string]string{
			"foo2":  "bar2",
			"code2": "one2",
		},
		ServerConfig:     serverConfig,
		SendTimestamps:   true,
		MetricExpiration: 120 * time.Minute,
		ResourceConstantLabels: resourcetotelemetry.Config{
			Included: []string{"*"},
		},
	}
	factory := NewFactory()
	set := exportertest.NewNopSettings(metadata.Type)
	exp, err := factory.CreateMetrics(t.Context(), set, cfg)
	require.NoError(t, err)

	tlscs := configtls.ClientConfig{
		Config: configtls.Config{
			CAFile:   "./testdata/certs/ca.crt",
			CertFile: "./testdata/certs/client.crt",
			KeyFile:  "./testdata/certs/client.key",
		},
		ServerName: "localhost",
	}
	tls, err := tlscs.LoadTLSConfig(t.Context())
	assert.NoError(t, err)
	httpClient := &http.Client{
		Transport: &http.Transport{
			TLSClientConfig: tls,
		},
	}

	defer func() {
		require.NoError(t, exp.Shutdown(t.Context()))
	}()

	assert.NotNil(t, exp)

	require.NoError(t, exp.Start(t.Context(), componenttest.NewNopHost()))

	md := testdata.GenerateMetricsOneMetric()
	assert.NotNil(t, md)

	assert.NoError(t, exp.ConsumeMetrics(t.Context(), md))

	rsp, err := httpClient.Get("https://" + addr + "/metrics")
	require.NoError(t, err, "Failed to perform a scrape")

	assert.Equal(t, http.StatusOK, rsp.StatusCode, "Mismatched HTTP response status code")

	blob, _ := io.ReadAll(rsp.Body)
	_ = rsp.Body.Close()

	want := []string{
		`# HELP test_counter_int_total`,
		`# TYPE test_counter_int_total counter`,
		`test_counter_int_total{code2="one2",foo2="bar2",label_1="label-value-1",otel_scope_name="",otel_scope_schema_url="",otel_scope_version="",resource_attr="resource-attr-val-1"} 123 1581452773000`,
		`test_counter_int_total{code2="one2",foo2="bar2",label_2="label-value-2",otel_scope_name="",otel_scope_schema_url="",otel_scope_version="",resource_attr="resource-attr-val-1"} 456 1581452773000`,
	}

	for _, w := range want {
		assert.Contains(t, string(blob), w, "Missing %v from response:\n%v", w, string(blob))
	}
}

// See: https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/4986
func TestPrometheusExporter_endToEndMultipleTargets(t *testing.T) {
	addr := testutil.GetAvailableLocalAddress(t)
	serverConfig := confighttp.NewDefaultServerConfig()
	serverConfig.NetAddr = confignet.AddrConfig{
		Transport: "tcp",
		Endpoint:  addr,
	}
	cfg := &Config{
		Namespace: "test",
		ConstLabels: map[string]string{
			"foo1":  "bar1",
			"code1": "one1",
		},
		ServerConfig:     serverConfig,
		MetricExpiration: 120 * time.Minute,
	}

	factory := NewFactory()
	set := exportertest.NewNopSettings(metadata.Type)
	exp, err := factory.CreateMetrics(t.Context(), set, cfg)
	assert.NoError(t, err)

	defer func() {
		require.NoError(t, exp.Shutdown(t.Context()))
	}()

	assert.NotNil(t, exp)

	require.NoError(t, exp.Start(t.Context(), componenttest.NewNopHost()))

	// Should accumulate multiple metrics from different targets
	assert.NoError(t, exp.ConsumeMetrics(t.Context(), metricBuilder(128, "metric_1_", "cpu-exporter", "localhost:8080")))
	assert.NoError(t, exp.ConsumeMetrics(t.Context(), metricBuilder(128, "metric_1_", "cpu-exporter", "localhost:8081")))

	for delta := 0; delta <= 20; delta += 10 {
		assert.NoError(t, exp.ConsumeMetrics(t.Context(), metricBuilder(int64(delta), "metric_2_", "cpu-exporter", "localhost:8080")))
		assert.NoError(t, exp.ConsumeMetrics(t.Context(), metricBuilder(int64(delta), "metric_2_", "cpu-exporter", "localhost:8081")))

		res, err1 := http.Get("http://" + addr + "/metrics")
		require.NoError(t, err1, "Failed to perform a scrape")

		assert.Equal(t, http.StatusOK, res.StatusCode, "Mismatched HTTP response status code")
		blob, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		want := []string{
			`# HELP test_metric_1_this_one_there_where_bytes_total Extra ones`,
			`# TYPE test_metric_1_this_one_there_where_bytes_total counter`,
			fmt.Sprintf(`test_metric_1_this_one_there_where_bytes_total{arch="x86",code1="one1",foo1="bar1",instance="localhost:8080",job="cpu-exporter",os="windows",otel_scope_name="",otel_scope_schema_url="",otel_scope_version=""} %v`, 99+128),
			fmt.Sprintf(`test_metric_1_this_one_there_where_bytes_total{arch="x86",code1="one1",foo1="bar1",instance="localhost:8080",job="cpu-exporter",os="linux",otel_scope_name="",otel_scope_schema_url="",otel_scope_version=""} %v`, 100+128),
			fmt.Sprintf(`test_metric_1_this_one_there_where_bytes_total{arch="x86",code1="one1",foo1="bar1",instance="localhost:8081",job="cpu-exporter",os="windows",otel_scope_name="",otel_scope_schema_url="",otel_scope_version=""} %v`, 99+128),
			fmt.Sprintf(`test_metric_1_this_one_there_where_bytes_total{arch="x86",code1="one1",foo1="bar1",instance="localhost:8081",job="cpu-exporter",os="linux",otel_scope_name="",otel_scope_schema_url="",otel_scope_version=""} %v`, 100+128),
			`# HELP test_metric_2_this_one_there_where_bytes_total Extra ones`,
			`# TYPE test_metric_2_this_one_there_where_bytes_total counter`,
			fmt.Sprintf(`test_metric_2_this_one_there_where_bytes_total{arch="x86",code1="one1",foo1="bar1",instance="localhost:8080",job="cpu-exporter",os="windows",otel_scope_name="",otel_scope_schema_url="",otel_scope_version=""} %v`, 99+delta),
			fmt.Sprintf(`test_metric_2_this_one_there_where_bytes_total{arch="x86",code1="one1",foo1="bar1",instance="localhost:8080",job="cpu-exporter",os="linux",otel_scope_name="",otel_scope_schema_url="",otel_scope_version=""} %v`, 100+delta),
			fmt.Sprintf(`test_metric_2_this_one_there_where_bytes_total{arch="x86",code1="one1",foo1="bar1",instance="localhost:8081",job="cpu-exporter",os="windows",otel_scope_name="",otel_scope_schema_url="",otel_scope_version=""} %v`, 99+delta),
			fmt.Sprintf(`test_metric_2_this_one_there_where_bytes_total{arch="x86",code1="one1",foo1="bar1",instance="localhost:8081",job="cpu-exporter",os="linux",otel_scope_name="",otel_scope_schema_url="",otel_scope_version=""} %v`, 100+delta),
		}

		for _, w := range want {
			assert.Contains(t, string(blob), w, "Missing %v from response:\n%v", w, string(blob))
		}
	}

	// Expired metrics should be removed during first scrape
	exp.(*wrapMetricsExporter).exporter.collector.accumulator.(*lastValueAccumulator).metricExpiration = 1 * time.Millisecond
	time.Sleep(10 * time.Millisecond)

	res, err := http.Get("http://" + addr + "/metrics")
	require.NoError(t, err, "Failed to perform a scrape")

	assert.Equal(t, http.StatusOK, res.StatusCode, "Mismatched HTTP response status code")
	blob, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	require.Emptyf(t, string(blob), "Metrics did not expire")
}

func TestPrometheusExporter_endToEnd(t *testing.T) {
	addr := testutil.GetAvailableLocalAddress(t)
	serverConfig := confighttp.NewDefaultServerConfig()
	serverConfig.NetAddr = confignet.AddrConfig{
		Transport: "tcp",
		Endpoint:  addr,
	}
	cfg := &Config{
		Namespace: "test",
		ConstLabels: map[string]string{
			"foo1":  "bar1",
			"code1": "one1",
		},
		ServerConfig:     serverConfig,
		MetricExpiration: 120 * time.Minute,
	}

	factory := NewFactory()
	set := exportertest.NewNopSettings(metadata.Type)
	exp, err := factory.CreateMetrics(t.Context(), set, cfg)
	assert.NoError(t, err)

	defer func() {
		require.NoError(t, exp.Shutdown(t.Context()))
	}()

	assert.NotNil(t, exp)

	require.NoError(t, exp.Start(t.Context(), componenttest.NewNopHost()))

	// Should accumulate multiple metrics
	assert.NoError(t, exp.ConsumeMetrics(t.Context(), metricBuilder(128, "metric_1_", "cpu-exporter", "localhost:8080")))

	for delta := 0; delta <= 20; delta += 10 {
		assert.NoError(t, exp.ConsumeMetrics(t.Context(), metricBuilder(int64(delta), "metric_2_", "cpu-exporter", "localhost:8080")))

		res, err1 := http.Get("http://" + addr + "/metrics")
		require.NoError(t, err1, "Failed to perform a scrape")

		assert.Equal(t, http.StatusOK, res.StatusCode, "Mismatched HTTP response status code")
		blob, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		want := []string{
			`# HELP test_metric_1_this_one_there_where_bytes_total Extra ones`,
			`# TYPE test_metric_1_this_one_there_where_bytes_total counter`,
			fmt.Sprintf(`test_metric_1_this_one_there_where_bytes_total{arch="x86",code1="one1",foo1="bar1",instance="localhost:8080",job="cpu-exporter",os="windows",otel_scope_name="",otel_scope_schema_url="",otel_scope_version=""} %v`, 99+128),
			fmt.Sprintf(`test_metric_1_this_one_there_where_bytes_total{arch="x86",code1="one1",foo1="bar1",instance="localhost:8080",job="cpu-exporter",os="linux",otel_scope_name="",otel_scope_schema_url="",otel_scope_version=""} %v`, 100+128),
			`# HELP test_metric_2_this_one_there_where_bytes_total Extra ones`,
			`# TYPE test_metric_2_this_one_there_where_bytes_total counter`,
			fmt.Sprintf(`test_metric_2_this_one_there_where_bytes_total{arch="x86",code1="one1",foo1="bar1",instance="localhost:8080",job="cpu-exporter",os="windows",otel_scope_name="",otel_scope_schema_url="",otel_scope_version=""} %v`, 99+delta),
			fmt.Sprintf(`test_metric_2_this_one_there_where_bytes_total{arch="x86",code1="one1",foo1="bar1",instance="localhost:8080",job="cpu-exporter",os="linux",otel_scope_name="",otel_scope_schema_url="",otel_scope_version=""} %v`, 100+delta),
		}

		for _, w := range want {
			assert.Contains(t, string(blob), w, "Missing %v from response:\n%v", w, string(blob))
		}
	}

	// Expired metrics should be removed during first scrape
	exp.(*wrapMetricsExporter).exporter.collector.accumulator.(*lastValueAccumulator).metricExpiration = 1 * time.Millisecond
	time.Sleep(10 * time.Millisecond)

	res, err := http.Get("http://" + addr + "/metrics")
	require.NoError(t, err, "Failed to perform a scrape")

	assert.Equal(t, http.StatusOK, res.StatusCode, "Mismatched HTTP response status code")
	blob, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	require.Emptyf(t, string(blob), "Metrics did not expire")
}

func TestPrometheusExporter_endToEndWithTimestamps(t *testing.T) {
	addr := testutil.GetAvailableLocalAddress(t)
	serverConfig := confighttp.NewDefaultServerConfig()
	serverConfig.NetAddr = confignet.AddrConfig{
		Transport: "tcp",
		Endpoint:  addr,
	}
	cfg := &Config{
		Namespace: "test",
		ConstLabels: map[string]string{
			"foo2":  "bar2",
			"code2": "one2",
		},
		ServerConfig:     serverConfig,
		SendTimestamps:   true,
		MetricExpiration: 120 * time.Minute,
	}

	factory := NewFactory()
	set := exportertest.NewNopSettings(metadata.Type)
	exp, err := factory.CreateMetrics(t.Context(), set, cfg)
	assert.NoError(t, err)

	defer func() {
		require.NoError(t, exp.Shutdown(t.Context()))
	}()

	assert.NotNil(t, exp)
	require.NoError(t, exp.Start(t.Context(), componenttest.NewNopHost()))

	// Should accumulate multiple metrics

	assert.NoError(t, exp.ConsumeMetrics(t.Context(), metricBuilder(128, "metric_1_", "node-exporter", "localhost:8080")))

	for delta := 0; delta <= 20; delta += 10 {
		assert.NoError(t, exp.ConsumeMetrics(t.Context(), metricBuilder(int64(delta), "metric_2_", "node-exporter", "localhost:8080")))

		res, err1 := http.Get("http://" + addr + "/metrics")
		require.NoError(t, err1, "Failed to perform a scrape")

		assert.Equal(t, http.StatusOK, res.StatusCode, "Mismatched HTTP response status code")
		blob, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		want := []string{
			`# HELP test_metric_1_this_one_there_where_bytes_total Extra ones`,
			`# TYPE test_metric_1_this_one_there_where_bytes_total counter`,
			fmt.Sprintf(`test_metric_1_this_one_there_where_bytes_total{arch="x86",code2="one2",foo2="bar2",instance="localhost:8080",job="node-exporter",os="windows",otel_scope_name="",otel_scope_schema_url="",otel_scope_version=""} %v %v`, 99+128, 1543160298100+128000),
			fmt.Sprintf(`test_metric_1_this_one_there_where_bytes_total{arch="x86",code2="one2",foo2="bar2",instance="localhost:8080",job="node-exporter",os="linux",otel_scope_name="",otel_scope_schema_url="",otel_scope_version=""} %v %v`, 100+128, 1543160298100),
			`# HELP test_metric_2_this_one_there_where_bytes_total Extra ones`,
			`# TYPE test_metric_2_this_one_there_where_bytes_total counter`,
			fmt.Sprintf(`test_metric_2_this_one_there_where_bytes_total{arch="x86",code2="one2",foo2="bar2",instance="localhost:8080",job="node-exporter",os="windows",otel_scope_name="",otel_scope_schema_url="",otel_scope_version=""} %v %v`, 99+delta, 1543160298100+delta*1000),
			fmt.Sprintf(`test_metric_2_this_one_there_where_bytes_total{arch="x86",code2="one2",foo2="bar2",instance="localhost:8080",job="node-exporter",os="linux",otel_scope_name="",otel_scope_schema_url="",otel_scope_version=""} %v %v`, 100+delta, 1543160298100),
		}

		for _, w := range want {
			assert.Contains(t, string(blob), w, "Missing %v from response:\n%v", w, string(blob))
		}
	}

	// Expired metrics should be removed during first scrape
	exp.(*wrapMetricsExporter).exporter.collector.accumulator.(*lastValueAccumulator).metricExpiration = 1 * time.Millisecond
	time.Sleep(10 * time.Millisecond)

	res, err := http.Get("http://" + addr + "/metrics")
	require.NoError(t, err, "Failed to perform a scrape")

	assert.Equal(t, http.StatusOK, res.StatusCode, "Mismatched HTTP response status code")
	blob, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	require.Emptyf(t, string(blob), "Metrics did not expire")
}

func TestPrometheusExporter_endToEndWithResource(t *testing.T) {
	addr := testutil.GetAvailableLocalAddress(t)
	serverConfig := confighttp.NewDefaultServerConfig()
	serverConfig.NetAddr = confignet.AddrConfig{
		Transport: "tcp",
		Endpoint:  addr,
	}
	cfg := &Config{
		Namespace: "test",
		ConstLabels: map[string]string{
			"foo2":  "bar2",
			"code2": "one2",
		},
		ServerConfig:     serverConfig,
		SendTimestamps:   true,
		MetricExpiration: 120 * time.Minute,
		ResourceConstantLabels: resourcetotelemetry.Config{
			Included: []string{"*"},
		},
	}

	factory := NewFactory()
	set := exportertest.NewNopSettings(metadata.Type)
	exp, err := factory.CreateMetrics(t.Context(), set, cfg)
	assert.NoError(t, err)

	defer func() {
		require.NoError(t, exp.Shutdown(t.Context()))
	}()

	assert.NotNil(t, exp)
	require.NoError(t, exp.Start(t.Context(), componenttest.NewNopHost()))

	md := testdata.GenerateMetricsOneMetric()
	assert.NotNil(t, md)

	assert.NoError(t, exp.ConsumeMetrics(t.Context(), md))

	rsp, err := http.Get("http://" + addr + "/metrics")
	require.NoError(t, err, "Failed to perform a scrape")

	assert.Equal(t, http.StatusOK, rsp.StatusCode, "Mismatched HTTP response status code")

	blob, _ := io.ReadAll(rsp.Body)
	_ = rsp.Body.Close()

	want := []string{
		`# HELP test_counter_int_total`,
		`# TYPE test_counter_int_total counter`,
		`test_counter_int_total{code2="one2",foo2="bar2",label_1="label-value-1",otel_scope_name="",otel_scope_schema_url="",otel_scope_version="",resource_attr="resource-attr-val-1"} 123 1581452773000`,
		`test_counter_int_total{code2="one2",foo2="bar2",label_2="label-value-2",otel_scope_name="",otel_scope_schema_url="",otel_scope_version="",resource_attr="resource-attr-val-1"} 456 1581452773000`,
	}

	for _, w := range want {
		assert.Contains(t, string(blob), w, "Missing %v from response:\n%v", w, string(blob))
	}
}

func metricBuilder(delta int64, prefix, job, instance string) pmetric.Metrics {
	md := pmetric.NewMetrics()
	rms := md.ResourceMetrics().AppendEmpty()
	rms0 := md.ResourceMetrics().At(0)
	rms0.Resource().Attributes().PutStr("service.name", job)
	rms0.Resource().Attributes().PutStr("service.instance.id", instance)

	ms := rms.ScopeMetrics().AppendEmpty().Metrics()

	m1 := ms.AppendEmpty()
	m1.SetName(prefix + "this/one/there(where)")
	m1.SetDescription("Extra ones")
	m1.SetUnit("By")
	d1 := m1.SetEmptySum()
	d1.SetIsMonotonic(true)
	d1.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
	dp1 := d1.DataPoints().AppendEmpty()
	dp1.SetStartTimestamp(pcommon.NewTimestampFromTime(time.Unix(1543160298+delta, 100000090)))
	dp1.SetTimestamp(pcommon.NewTimestampFromTime(time.Unix(1543160298+delta, 100000997)))
	dp1.Attributes().PutStr("os", "windows")
	dp1.Attributes().PutStr("arch", "x86")
	dp1.SetIntValue(99 + delta)

	m2 := ms.AppendEmpty()
	m2.SetName(prefix + "this/one/there(where)")
	m2.SetDescription("Extra ones")
	m2.SetUnit("By")
	d2 := m2.SetEmptySum()
	d2.SetIsMonotonic(true)
	d2.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
	dp2 := d2.DataPoints().AppendEmpty()
	dp2.SetStartTimestamp(pcommon.NewTimestampFromTime(time.Unix(1543160298, 100000090)))
	dp2.SetTimestamp(pcommon.NewTimestampFromTime(time.Unix(1543160298, 100000997)))
	dp2.Attributes().PutStr("os", "linux")
	dp2.Attributes().PutStr("arch", "x86")
	dp2.SetIntValue(100 + delta)

	return md
}

func TestPrometheusExporter_TranslationStrategies(t *testing.T) {
	tests := []struct {
		name         string
		config       *Config
		extraHeaders map[string]string
		want         string
	}{
		{
			name:   "Default (no translation_strategy set)",
			config: &Config{},
			want: `# HELP target_info Target metadata
# TYPE target_info gauge
target_info{instance="test-instance",job="test-service",service_instance_id="test-instance",service_name="test-service"} 1
# HELP this_one_there_where_bytes_total Extra ones
# TYPE this_one_there_where_bytes_total counter
this_one_there_where_bytes_total{arch="x86",instance="test-instance",job="test-service",os="linux",otel_scope_name="",otel_scope_schema_url="",otel_scope_version=""} 100
this_one_there_where_bytes_total{arch="x86",instance="test-instance",job="test-service",os="windows",otel_scope_name="",otel_scope_schema_url="",otel_scope_version=""} 99
`,
		},
		{
			name: "UnderscoreEscapingWithSuffixes",
			config: &Config{
				TranslationStrategy: TranslationStrategyUnderscoreEscapingWithSuffixes,
			},
			want: `# HELP target_info Target metadata
# TYPE target_info gauge
target_info{instance="test-instance",job="test-service",service_instance_id="test-instance",service_name="test-service"} 1
# HELP this_one_there_where_bytes_total Extra ones
# TYPE this_one_there_where_bytes_total counter
this_one_there_where_bytes_total{arch="x86",instance="test-instance",job="test-service",os="linux",otel_scope_name="",otel_scope_schema_url="",otel_scope_version=""} 100
this_one_there_where_bytes_total{arch="x86",instance="test-instance",job="test-service",os="windows",otel_scope_name="",otel_scope_schema_url="",otel_scope_version=""} 99
`,
		},
		{
			name: "UnderscoreEscapingWithoutSuffixes",
			config: &Config{
				TranslationStrategy: TranslationStrategyUnderscoreEscapingWithoutSuffixes,
			},
			want: `# HELP target_info Target metadata
# TYPE target_info gauge
target_info{instance="test-instance",job="test-service",service_instance_id="test-instance",service_name="test-service"} 1
# HELP this_one_there_where Extra ones
# TYPE this_one_there_where counter
this_one_there_where{arch="x86",instance="test-instance",job="test-service",os="linux",otel_scope_name="",otel_scope_schema_url="",otel_scope_version=""} 100
this_one_there_where{arch="x86",instance="test-instance",job="test-service",os="windows",otel_scope_name="",otel_scope_schema_url="",otel_scope_version=""} 99
`,
		},
		{
			name: "NoUTF8EscapingWithSuffixes/escaping=allow-utf-8",
			config: &Config{
				TranslationStrategy: TranslationStrategyNoUTF8EscapingWithSuffixes,
			},
			extraHeaders: map[string]string{
				"Accept": "application/openmetrics-text;version=1.0.0;escaping=allow-utf-8;q=0.6,application/openmetrics-text;version=0.0.1;q=0.5,text/plain;version=1.0.0;escaping=allow-utf-8;q=0.4,text/plain;version=0.0.4;q=0.3,*/*;q=0.2",
			},
			want: `# HELP target_info Target metadata
# TYPE target_info gauge
target_info{instance="test-instance",job="test-service","service.instance.id"="test-instance","service.name"="test-service"} 1
# HELP "this/one/there(where)_bytes_total" Extra ones
# TYPE "this/one/there(where)_bytes_total" counter
{"this/one/there(where)_bytes_total",arch="x86",instance="test-instance",job="test-service",os="linux",otel_scope_name="",otel_scope_schema_url="",otel_scope_version=""} 100
{"this/one/there(where)_bytes_total",arch="x86",instance="test-instance",job="test-service",os="windows",otel_scope_name="",otel_scope_schema_url="",otel_scope_version=""} 99
`,
		},
		{
			name: "NoUTF8EscapingWithSuffixes/escaping=underscores",
			config: &Config{
				TranslationStrategy: TranslationStrategyNoUTF8EscapingWithSuffixes,
			},
			extraHeaders: map[string]string{
				"Accept": "application/openmetrics-text;version=1.0.0;escaping=underscores;q=0.5,application/openmetrics-text;version=0.0.1;q=0.4,text/plain;version=1.0.0;escaping=underscores;q=0.3,text/plain;version=0.0.4;q=0.2,/;q=0.1",
			},
			want: `# HELP target_info Target metadata
# TYPE target_info gauge
target_info{instance="test-instance",job="test-service",service_instance_id="test-instance",service_name="test-service"} 1
# HELP this_one_there_where__bytes_total Extra ones
# TYPE this_one_there_where__bytes_total counter
this_one_there_where__bytes_total{arch="x86",instance="test-instance",job="test-service",os="linux",otel_scope_name="",otel_scope_schema_url="",otel_scope_version=""} 100
this_one_there_where__bytes_total{arch="x86",instance="test-instance",job="test-service",os="windows",otel_scope_name="",otel_scope_schema_url="",otel_scope_version=""} 99
`,
		},
		{
			name: "NoTranslation/escaping=allow-utf-8",
			config: &Config{
				TranslationStrategy: TranslationStrategyNoTranslation,
			},
			extraHeaders: map[string]string{
				"Accept": "application/openmetrics-text;version=1.0.0;escaping=allow-utf-8;q=0.6,application/openmetrics-text;version=0.0.1;q=0.5,text/plain;version=1.0.0;escaping=allow-utf-8;q=0.4,text/plain;version=0.0.4;q=0.3,*/*;q=0.2",
			},
			want: `# HELP target_info Target metadata
# TYPE target_info gauge
target_info{instance="test-instance",job="test-service","service.instance.id"="test-instance","service.name"="test-service"} 1
# HELP "this/one/there(where)" Extra ones
# TYPE "this/one/there(where)" counter
{"this/one/there(where)",arch="x86",instance="test-instance",job="test-service",os="linux",otel_scope_name="",otel_scope_schema_url="",otel_scope_version=""} 100
{"this/one/there(where)",arch="x86",instance="test-instance",job="test-service",os="windows",otel_scope_name="",otel_scope_schema_url="",otel_scope_version=""} 99
`,
		},
		{
			name: "NoTranslation/escaping=underscores",
			config: &Config{
				TranslationStrategy: TranslationStrategyNoTranslation,
			},
			extraHeaders: map[string]string{
				"Accept": "application/openmetrics-text;version=1.0.0;escaping=underscores;q=0.5,application/openmetrics-text;version=0.0.1;q=0.4,text/plain;version=1.0.0;escaping=underscores;q=0.3,text/plain;version=0.0.4;q=0.2,/;q=0.1",
			},
			want: `# HELP target_info Target metadata
# TYPE target_info gauge
target_info{instance="test-instance",job="test-service",service_instance_id="test-instance",service_name="test-service"} 1
# HELP this_one_there_where_ Extra ones
# TYPE this_one_there_where_ counter
this_one_there_where_{arch="x86",instance="test-instance",job="test-service",os="linux",otel_scope_name="",otel_scope_schema_url="",otel_scope_version=""} 100
this_one_there_where_{arch="x86",instance="test-instance",job="test-service",os="windows",otel_scope_name="",otel_scope_schema_url="",otel_scope_version=""} 99
`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Configure the exporter
			addr := testutil.GetAvailableLocalAddress(t)
			cfg := tt.config
			serverConfig := confighttp.NewDefaultServerConfig()
			serverConfig.NetAddr = confignet.AddrConfig{
				Transport: "tcp",
				Endpoint:  addr,
			}
			cfg.ServerConfig = serverConfig
			cfg.MetricExpiration = 120 * time.Minute

			factory := NewFactory()
			set := exportertest.NewNopSettings(metadata.Type)
			exp, err := factory.CreateMetrics(t.Context(), set, cfg)
			require.NoError(t, err)

			defer func() {
				require.NoError(t, exp.Shutdown(t.Context()))
			}()

			assert.NotNil(t, exp)
			require.NoError(t, exp.Start(t.Context(), componenttest.NewNopHost()))

			md := metricBuilder(0, "", "test-service", "test-instance")
			assert.NoError(t, exp.ConsumeMetrics(t.Context(), md))

			// Scrape metrics, with the Accept header set to the value specified in the test case
			req, err := http.NewRequest(http.MethodGet, "http://"+addr+"/metrics", http.NoBody)
			require.NoError(t, err)
			for k, v := range tt.extraHeaders {
				req.Header.Set(k, v)
			}
			res, err := http.DefaultClient.Do(req)
			require.NoError(t, err, "Failed to perform a scrape")
			assert.Equal(t, http.StatusOK, res.StatusCode, "Mismatched HTTP response status code")

			blob, _ := io.ReadAll(res.Body)
			_ = res.Body.Close()
			output := string(blob)

			assert.Equal(t, tt.want, output)
		})
	}
}

// TestPrometheusExporter_ContentNegotiation checks escaping after translation,
// including when UTF-8 is requested only on formats the exporter does not serve.
func TestPrometheusExporter_ContentNegotiation(t *testing.T) {
	const prometheusAccept = "application/openmetrics-text;version=1.0.0;escaping=allow-utf-8;q=0.6,application/openmetrics-text;version=0.0.1;q=0.5,text/plain;version=1.0.0;escaping=allow-utf-8;q=0.4,text/plain;version=0.0.4;q=0.3,*/*;q=0.2"
	tests := []struct {
		name              string
		accept            string
		enableOpenMetrics bool
		wantContentType   string
		wantUTF8          bool
	}{
		{
			name:            "Prometheus scrape preserves UTF-8 without OpenMetrics",
			accept:          prometheusAccept,
			wantContentType: "text/plain; version=1.0.0; charset=utf-8; escaping=allow-utf-8",
			wantUTF8:        true,
		},
		{
			name:              "OpenMetrics honors its explicit UTF-8 request",
			accept:            prometheusAccept,
			enableOpenMetrics: true,
			wantContentType:   "application/openmetrics-text; version=1.0.0; charset=utf-8; escaping=allow-utf-8",
			wantUTF8:          true,
		},
		{
			name:            "text 1.0.0 honors its explicit UTF-8 request",
			accept:          "text/plain;version=1.0.0;escaping=allow-utf-8",
			wantContentType: "text/plain; version=1.0.0; charset=utf-8; escaping=allow-utf-8",
			wantUTF8:        true,
		},
		{
			name:            "selected escaping overrides an unsupported UTF-8 offer",
			accept:          "application/openmetrics-text;version=1.0.0;escaping=allow-utf-8;q=0.9,text/plain;version=0.0.4;escaping=underscores;q=0.8",
			wantContentType: "text/plain; version=0.0.4; charset=utf-8; escaping=underscores",
		},
		{
			name:            "unsupported UTF-8 offer falls back to underscore escaping",
			accept:          "application/openmetrics-text;version=1.0.0;escaping=allow-utf-8;q=0.9,text/plain;version=0.0.4;q=0.8",
			wantContentType: "text/plain; version=0.0.4; charset=utf-8; escaping=underscores",
		},
		{
			name:            "missing Accept header uses underscore escaping",
			wantContentType: "text/plain; version=0.0.4; charset=utf-8; escaping=underscores",
		},
	}
	for _, strategy := range []TranslationStrategy{TranslationStrategyNoUTF8EscapingWithSuffixes, TranslationStrategyNoTranslation} {
		t.Run(string(strategy), func(t *testing.T) {
			for _, tt := range tests {
				t.Run(tt.name, func(t *testing.T) {
					cfg := createDefaultConfig().(*Config)
					cfg.ServerConfig.NetAddr.Endpoint = "localhost:8889"
					cfg.TranslationStrategy = strategy
					cfg.EnableOpenMetrics = tt.enableOpenMetrics
					exp, err := newPrometheusExporter(cfg, exportertest.NewNopSettings(metadata.Type))
					require.NoError(t, err)

					md := pmetric.NewMetrics()
					metric := md.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty().Metrics().AppendEmpty()
					metric.SetName("foo.bar")
					metric.SetDescription("Example counter")
					metric.SetUnit("By")
					sum := metric.SetEmptySum()
					sum.SetIsMonotonic(true)
					sum.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
					dp := sum.DataPoints().AppendEmpty()
					dp.SetIntValue(7)
					dp.Attributes().PutStr("my.label", "value")
					require.NoError(t, exp.ConsumeMetrics(t.Context(), md))

					req := httptest.NewRequest(http.MethodGet, "/metrics", http.NoBody)
					if tt.accept != "" {
						req.Header.Set("Accept", tt.accept)
					}
					res := httptest.NewRecorder()
					exp.handler.ServeHTTP(res, req)
					require.Equal(t, http.StatusOK, res.Code)
					assert.Equal(t, tt.wantContentType, res.Header().Get("Content-Type"))

					wantName, wantLabel := "foo_bar", "my_label"
					if tt.wantUTF8 {
						wantName, wantLabel = "foo.bar", `"my.label"`
					}
					if strategy == TranslationStrategyNoUTF8EscapingWithSuffixes {
						wantName += "_bytes_total"
					}
					wantSamplePrefix := wantName + "{"
					if tt.wantUTF8 {
						wantSamplePrefix = `{"` + wantName + `",`
					}
					wantValue := "7"
					if tt.enableOpenMetrics {
						wantValue = "7.0"
					}
					wantSample := wantSamplePrefix + wantLabel + `="value",otel_scope_name="",otel_scope_schema_url="",otel_scope_version=""} ` + wantValue + "\n"
					assert.Contains(t, res.Body.String(), wantSample)
				})
			}
		})
	}
}

func TestPrometheusExporter_BackgroundCleanup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		expiration := 5 * time.Minute
		c := newCollector(&Config{MetricExpiration: expiration}, zap.NewNop(), nil)
		a := c.accumulator.(*lastValueAccumulator)

		staleMetric := pmetric.NewMetric()
		staleMetric.SetName("stale_accumulated")
		a.registeredMetrics.Store("stale_acc_key", &accumulatedValue{
			value:           staleMetric,
			resourceAttrs:   pcommon.NewMap(),
			scopeAttributes: pcommon.NewMap(),
			updated:         time.Now().Add(-10 * time.Minute),
		})
		freshMetric := pmetric.NewMetric()
		freshMetric.SetName("fresh_accumulated")
		a.registeredMetrics.Store("fresh_acc_key", &accumulatedValue{
			value:           freshMetric,
			resourceAttrs:   pcommon.NewMap(),
			scopeAttributes: pcommon.NewMap(),
			updated:         time.Now().Add(time.Hour),
		})
		a.targetInfosMu.Lock()
		a.targetInfos["stale_target"] = cachedTargetInfo{
			attrs:   pcommon.NewMap(),
			ts:      100,
			updated: time.Now().Add(-10 * time.Minute),
		}
		a.targetInfos["fresh_target"] = cachedTargetInfo{
			attrs:   pcommon.NewMap(),
			ts:      100,
			updated: time.Now().Add(time.Hour),
		}
		a.targetInfosMu.Unlock()

		gaugeType := io_prometheus_client.MetricType_GAUGE
		c.metricFamilies.Store("stale_metric", metricFamily{
			lastSeen: time.Now().Add(-10 * time.Minute),
			mf: &io_prometheus_client.MetricFamily{
				Name: new("stale_metric"),
				Help: new("should be cleaned up"),
				Type: &gaugeType,
			},
		})
		c.metricFamilies.Store("fresh_metric", metricFamily{
			lastSeen: time.Now().Add(time.Hour),
			mf: &io_prometheus_client.MetricFamily{
				Name: new("fresh_metric"),
				Help: new("should remain"),
				Type: &gaugeType,
			},
		})

		stopCh := make(chan struct{})
		go func() {
			ticker := time.NewTicker(expiration)
			defer ticker.Stop()
			for {
				select {
				case <-ticker.C:
					a.cleanupExpired()
					c.cleanupMetricFamilies()
				case <-stopCh:
					return
				}
			}
		}()
		defer close(stopCh)

		time.Sleep(expiration + time.Second)
		synctest.Wait()

		_, mfFound := c.metricFamilies.Load("stale_metric")
		assert.False(t, mfFound, "stale_metric should have been evicted")
		_, accFound := a.registeredMetrics.Load("stale_acc_key")
		assert.False(t, accFound, "stale_accumulated should have been evicted")

		_, ok := c.metricFamilies.Load("fresh_metric")
		assert.True(t, ok, "fresh_metric should not have been evicted")
		_, ok = a.registeredMetrics.Load("fresh_acc_key")
		assert.True(t, ok, "fresh_accumulated should not have been evicted")

		a.targetInfosMu.Lock()
		_, staleTargetFound := a.targetInfos["stale_target"]
		_, freshTargetFound := a.targetInfos["fresh_target"]
		a.targetInfosMu.Unlock()
		assert.False(t, staleTargetFound, "stale_target should have been evicted")
		assert.True(t, freshTargetFound, "fresh_target should not have been evicted")
	})
}

func TestPrometheusExporterResourceConstantLabels(t *testing.T) {
	addr := testutil.GetAvailableLocalAddress(t)
	serverConfig := confighttp.NewDefaultServerConfig()
	serverConfig.NetAddr.Endpoint = addr

	cfg := &Config{
		ServerConfig:           serverConfig,
		SendTimestamps:         true,
		MetricExpiration:       120 * time.Minute,
		ResourceConstantLabels: resourcetotelemetry.Config{Included: []string{"k8s.pod.*", "selected.attr"}},
	}

	factory := NewFactory()
	set := exportertest.NewNopSettings(metadata.Type)
	exp, err := factory.CreateMetrics(t.Context(), set, cfg)
	require.NoError(t, err)

	defer func() {
		require.NoError(t, exp.Shutdown(t.Context()))
	}()

	require.NoError(t, exp.Start(t.Context(), componenttest.NewNopHost()))

	md := testdata.GenerateMetricsOneMetric()
	res := md.ResourceMetrics().At(0).Resource()
	res.Attributes().PutStr("k8s.pod.name", "my-pod-123")
	res.Attributes().PutStr("selected.attr", "my-val")
	res.Attributes().PutStr("ignored.attr", "should-be-ignored")

	require.NoError(t, exp.ConsumeMetrics(t.Context(), md))

	rsp, err := http.Get("http://" + addr + "/metrics")
	require.NoError(t, err)
	defer rsp.Body.Close()
	assert.Equal(t, http.StatusOK, rsp.StatusCode)

	blob, err := io.ReadAll(rsp.Body)
	require.NoError(t, err)

	body := string(blob)
	assert.Contains(t, body, `k8s_pod_name="my-pod-123"`)
	assert.Contains(t, body, `selected_attr="my-val"`)
	assert.NotContains(t, body, `ignored_attr="should-be-ignored"`)
}

func TestPrometheusExporterResourceConstantLabelsCollisions(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.ServerConfig.NetAddr.Endpoint = "localhost:8889"
	cfg.MetricExpiration = 120 * time.Minute
	cfg.ConstLabels = map[string]string{
		"env":        "const-env",
		"const_only": "kept",
	}
	cfg.ResourceConstantLabels = resourcetotelemetry.Config{
		Included: []string{"*"},
	}

	factory := NewFactory()
	set := exportertest.NewNopSettings(metadata.Type)
	exp, err := factory.CreateMetrics(t.Context(), set, cfg)
	require.NoError(t, err)

	md := pmetric.NewMetrics()
	rm := md.ResourceMetrics().AppendEmpty()
	resAttrs := rm.Resource().Attributes()
	resAttrs.PutStr("service.name", "otel-collector")
	resAttrs.PutStr("service.instance.id", "localhost:8888")
	resAttrs.PutStr("job", "scraped-job")
	resAttrs.PutStr("k8s_pod_name", "pod-b")
	resAttrs.PutStr("k8s.pod.name", "pod-a")
	resAttrs.PutStr("env", "res-env")

	sm := rm.ScopeMetrics().AppendEmpty()
	sm.Scope().SetName("my-scope")
	sm.Scope().Attributes().PutStr("schema.url", "dropped")

	metric := sm.Metrics().AppendEmpty()
	metric.SetName("test_requests")
	dp := metric.SetEmptyGauge().DataPoints().AppendEmpty()
	dp.SetIntValue(5)

	require.NoError(t, exp.ConsumeMetrics(t.Context(), md))

	req := httptest.NewRequest(http.MethodGet, "/metrics", http.NoBody)
	res := httptest.NewRecorder()
	exp.(*wrapMetricsExporter).exporter.handler.ServeHTTP(res, req)
	require.Equal(t, http.StatusOK, res.Code)

	body := res.Body.String()
	assert.Contains(t, body, `test_requests{const_only="kept",env="res-env",instance="localhost:8888",job="otel-collector",k8s_pod_name="pod-a;pod-b",otel_scope_name="my-scope",otel_scope_schema_url="",otel_scope_version="",service_instance_id="localhost:8888",service_name="otel-collector"} 5`)
	assert.Contains(t, body, `target_info{env="res-env",instance="localhost:8888",job="otel-collector",k8s_pod_name="pod-a;pod-b",service_instance_id="localhost:8888",service_name="otel-collector"} 1`)
}

func TestPrometheusExporterDisableResourceToTelemetryConversion(t *testing.T) {
	for _, tc := range []struct {
		name        string
		gateEnabled bool
		wantAttr    bool
	}{
		{name: "enabled_by_default", gateEnabled: true, wantAttr: false},
		{name: "disabled", gateEnabled: false, wantAttr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer testutil.SetFeatureGateForTest(t, metadata.ExporterPrometheusDisableResourceToTelemetryConversionFeatureGate, tc.gateEnabled)()

			addr := testutil.GetAvailableLocalAddress(t)
			serverConfig := confighttp.NewDefaultServerConfig()
			serverConfig.NetAddr.Endpoint = addr

			cfg := &Config{
				ServerConfig:     serverConfig,
				SendTimestamps:   true,
				MetricExpiration: 120 * time.Minute,
				//nolint:staticcheck // test deprecated field
				ResourceToTelemetrySettings: resourcetotelemetry.Config{
					Enabled: true,
				},
			}

			factory := NewFactory()
			set := exportertest.NewNopSettings(metadata.Type)
			exp, err := factory.CreateMetrics(t.Context(), set, cfg)
			require.NoError(t, err)

			defer func() {
				require.NoError(t, exp.Shutdown(t.Context()))
			}()

			require.NoError(t, exp.Start(t.Context(), componenttest.NewNopHost()))

			md := testdata.GenerateMetricsOneMetric()
			require.NoError(t, exp.ConsumeMetrics(t.Context(), md))

			rsp, err := http.Get("http://" + addr + "/metrics")
			require.NoError(t, err)
			defer rsp.Body.Close()
			assert.Equal(t, http.StatusOK, rsp.StatusCode)

			blob, err := io.ReadAll(rsp.Body)
			require.NoError(t, err)

			body := string(blob)
			if tc.wantAttr {
				assert.Contains(t, body, `resource_attr="resource-attr-val-1"`)
			} else {
				assert.NotContains(t, body, `resource_attr="resource-attr-val-1"`)
			}
		})
	}
}

func TestPrometheusExporter_OpenMetricsExemplarFilteredAttributes(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.ServerConfig.NetAddr.Endpoint = "localhost:8889"
	cfg.EnableOpenMetrics = true
	exp, err := newPrometheusExporter(cfg, exportertest.NewNopSettings(metadata.Type))
	require.NoError(t, err)

	md := pmetric.NewMetrics()
	metric := md.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty().Metrics().AppendEmpty()
	metric.SetName("requests")
	sum := metric.SetEmptySum()
	sum.SetIsMonotonic(true)
	sum.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
	dp := sum.DataPoints().AppendEmpty()
	dp.SetIntValue(5)
	ex := dp.Exemplars().AppendEmpty()
	ex.SetIntValue(1)
	ex.SetTimestamp(pcommon.NewTimestampFromTime(time.Unix(1700000000, 0)))
	ex.FilteredAttributes().PutStr("http.status_code", "200")
	ex.FilteredAttributes().PutStr("..ignored", "bad")

	require.NoError(t, exp.ConsumeMetrics(t.Context(), md))

	req := httptest.NewRequest(http.MethodGet, "/metrics", http.NoBody)
	req.Header.Set("Accept", "application/openmetrics-text;version=1.0.0")
	res := httptest.NewRecorder()
	exp.handler.ServeHTTP(res, req)
	require.Equal(t, http.StatusOK, res.Code)

	body := res.Body.String()
	assert.Contains(t, body, `# {http_status_code="200"} 1.0 1.7e+09`)
	assert.NotContains(t, body, `http.status_code`)
	assert.NotContains(t, body, `ignored`)
	assert.True(t, strings.HasSuffix(body, "# EOF\n"))
}
