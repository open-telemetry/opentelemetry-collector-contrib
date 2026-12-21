// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package prometheusreceiver

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"
	"time"

	"github.com/prometheus/common/promslog"
	promcfg "github.com/prometheus/prometheus/config"
	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/model/relabel"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/featuregate"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/receiver/receivertest"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/common/testutil"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/prometheusreceiver/internal/metadata"
)

const targetExternalLabels = `
# HELP go_threads Number of OS threads created
# TYPE go_threads gauge
go_threads 19`

func TestExternalLabels(t *testing.T) {
	targets := []*testData{
		{
			name: "target1",
			pages: []mockPrometheusResponse{
				{code: 200, data: targetExternalLabels},
			},
			validateFunc: verifyExternalLabels,
		},
	}

	testComponent(t, targets, nil, func(cfg *PromConfig) {
		cfg.GlobalConfig.ExternalLabels = labels.FromStrings("key", "value")
	})
}

func verifyExternalLabels(t *testing.T, td *testData, rms []pmetric.ResourceMetrics) {
	verifyNumValidScrapeResults(t, td, rms)
	require.NotEmpty(t, rms, "At least one resource metric should be present")

	wantAttributes := td.attributes
	metrics1 := rms[0].ScopeMetrics().At(0).Metrics()
	ts1 := metrics1.At(0).Gauge().DataPoints().At(0).Timestamp()
	doCompare(t, "scrape-externalLabels", wantAttributes, rms[0], []metricExpectation{
		{
			"go_threads",
			pmetric.MetricTypeGauge,
			"",
			[]dataPointExpectation{
				{
					numberPointComparator: []numberPointComparator{
						compareTimestamp(ts1),
						compareDoubleValue(19),
						compareAttributes(map[string]string{"key": "value"}),
					},
				},
			},
			nil,
		},
	})
}

const targetLabelLimit1 = `
# HELP test_gauge0 This is my gauge
# TYPE test_gauge0 gauge
test_gauge0{label1="value1",label2="value2"} 10
`

func verifyLabelLimitTarget1(t *testing.T, td *testData, rms []pmetric.ResourceMetrics) {
	// each sample in the scraped metrics is within the configured label_limit, scrape should be successful
	verifyNumValidScrapeResults(t, td, rms)
	require.NotEmpty(t, rms, "At least one resource metric should be present")

	want := td.attributes
	metrics1 := rms[0].ScopeMetrics().At(0).Metrics()
	ts1 := metrics1.At(0).Gauge().DataPoints().At(0).Timestamp()

	doCompare(t, "scrape-labelLimit", want, rms[0], []metricExpectation{
		{
			"test_gauge0",
			pmetric.MetricTypeGauge,
			"",
			[]dataPointExpectation{
				{
					numberPointComparator: []numberPointComparator{
						compareTimestamp(ts1),
						compareDoubleValue(10),
						compareAttributes(map[string]string{"label1": "value1", "label2": "value2"}),
					},
				},
			},
			nil,
		},
	})
}

const targetLabelLimit2 = `
# HELP test_gauge0 This is my gauge
# TYPE test_gauge0 gauge
test_gauge0{label1="value1",label2="value2",label3="value3"} 10
`

func verifyFailedScrape(t *testing.T, _ *testData, rms []pmetric.ResourceMetrics) {
	// Scrape should be unsuccessful since limit is exceeded in target2
	for _, rm := range rms {
		metrics := getMetrics(rm)
		assertUp(t, 0, metrics)
	}
}

func TestLabelLimitConfig(t *testing.T) {
	targets := []*testData{
		{
			name: "target1",
			pages: []mockPrometheusResponse{
				{code: 200, data: targetLabelLimit1},
			},
			validateFunc: verifyLabelLimitTarget1,
		},
		{
			name: "target2",
			pages: []mockPrometheusResponse{
				{code: 200, data: targetLabelLimit2},
			},
			validateFunc:    verifyFailedScrape,
			validateScrapes: true,
		},
	}

	testComponent(t, targets, nil, func(cfg *PromConfig) {
		// set label limit in scrape_config
		for _, scrapeCfg := range cfg.ScrapeConfigs {
			scrapeCfg.LabelLimit = 5
		}
	})
}

const targetLabelLimits1 = `
# HELP test_gauge0 This is my gauge
# TYPE test_gauge0 gauge
test_gauge0{label1="value1",label2="value2"} 10

# HELP test_counter0 This is my counter
# TYPE test_counter0 counter
test_counter0{label1="value1",label2="value2"} 1

# HELP test_histogram0 This is my histogram
# TYPE test_histogram0 histogram
test_histogram0_bucket{label1="value1",label2="value2",le="0.1"} 1000
test_histogram0_bucket{label1="value1",label2="value2",le="0.5"} 1500
test_histogram0_bucket{label1="value1",label2="value2",le="1"} 2000
test_histogram0_bucket{label1="value1",label2="value2",le="+Inf"} 2500
test_histogram0_sum{label1="value1",label2="value2"} 5000
test_histogram0_count{label1="value1",label2="value2"} 2500

# HELP test_summary0 This is my summary
# TYPE test_summary0 summary
test_summary0{label1="value1",label2="value2",quantile="0.1"} 1
test_summary0{label1="value1",label2="value2",quantile="0.5"} 5
test_summary0{label1="value1",label2="value2",quantile="0.99"} 8
test_summary0_sum{label1="value1",label2="value2"} 5000
test_summary0_count{label1="value1",label2="value2"} 1000
`

func verifyLabelConfigTarget1(t *testing.T, td *testData, rms []pmetric.ResourceMetrics) {
	verifyNumValidScrapeResults(t, td, rms)
	require.NotEmpty(t, rms, "At least one resource metric should be present")

	want := td.attributes
	metrics1 := rms[0].ScopeMetrics().At(0).Metrics()
	ts1 := getTS(metrics1)

	e1 := []metricExpectation{
		{
			"test_counter0",
			pmetric.MetricTypeSum,
			"",
			[]dataPointExpectation{
				{
					numberPointComparator: []numberPointComparator{
						compareStartTimestamp(tsZero),
						compareTimestamp(ts1),
						compareDoubleValue(1),
						compareAttributes(map[string]string{"label1": "value1", "label2": "value2"}),
					},
				},
			},
			nil,
		},
		{
			"test_gauge0",
			pmetric.MetricTypeGauge,
			"",
			[]dataPointExpectation{
				{
					numberPointComparator: []numberPointComparator{
						compareTimestamp(ts1),
						compareDoubleValue(10),
						compareAttributes(map[string]string{"label1": "value1", "label2": "value2"}),
					},
				},
			},
			nil,
		},
		{
			"test_histogram0",
			pmetric.MetricTypeHistogram,
			"",
			[]dataPointExpectation{
				{
					histogramPointComparator: []histogramPointComparator{
						compareHistogramStartTimestamp(tsZero),
						compareHistogramTimestamp(ts1),
						compareHistogram(2500, 5000, []float64{0.1, 0.5, 1}, []uint64{1000, 500, 500, 500}),
						compareHistogramAttributes(map[string]string{"label1": "value1", "label2": "value2"}),
					},
				},
			},
			nil,
		},
		{
			"test_summary0",
			pmetric.MetricTypeSummary,
			"",
			[]dataPointExpectation{
				{
					summaryPointComparator: []summaryPointComparator{
						compareSummaryStartTimestamp(tsZero),
						compareSummaryTimestamp(ts1),
						compareSummary(1000, 5000, [][]float64{{0.1, 1}, {0.5, 5}, {0.99, 8}}),
						compareSummaryAttributes(map[string]string{"label1": "value1", "label2": "value2"}),
					},
				},
			},
			nil,
		},
	}
	doCompare(t, "scrape-label-config-test", want, rms[0], e1)
}

const targetLabelNameLimit = `
# HELP test_gauge0 This is my gauge
# TYPE test_gauge0 gauge
test_gauge0{label1="value1",labelNameExceedingLimit="value2"} 10

# HELP test_counter0 This is my counter
# TYPE test_counter0 counter
test_counter0{label1="value1",label2="value2"} 1
`

func TestLabelNameLimitConfig(t *testing.T) {
	targets := []*testData{
		{
			name: "target1",
			pages: []mockPrometheusResponse{
				{code: 200, data: targetLabelLimits1},
			},
			validateFunc: verifyLabelConfigTarget1,
		},
		{
			name: "target2",
			pages: []mockPrometheusResponse{
				{code: 200, data: targetLabelNameLimit},
			},
			validateFunc:    verifyFailedScrape,
			validateScrapes: true,
		},
	}

	testComponent(t, targets, nil, func(cfg *PromConfig) {
		// set label limit in scrape_config
		for _, scrapeCfg := range cfg.ScrapeConfigs {
			scrapeCfg.LabelNameLengthLimit = 20
		}
	})
}

const targetLabelValueLimit = `
# HELP test_gauge0 This is my gauge
# TYPE test_gauge0 gauge
test_gauge0{label1="value1",label2="label-value-exceeding-limit"} 10

# HELP test_counter0 This is my counter
# TYPE test_counter0 counter
test_counter0{label1="value1",label2="value2"} 1
`

func TestLabelValueLimitConfig(t *testing.T) {
	targets := []*testData{
		{
			name: "target1",
			pages: []mockPrometheusResponse{
				{code: 200, data: targetLabelLimits1},
			},
			validateFunc: verifyLabelConfigTarget1,
		},
		{
			name: "target2",
			pages: []mockPrometheusResponse{
				{code: 200, data: targetLabelValueLimit},
			},
			validateFunc:    verifyFailedScrape,
			validateScrapes: true,
		},
	}

	testComponent(t, targets, nil, func(cfg *PromConfig) {
		// set label name limit in scrape_config
		for _, scrapeCfg := range cfg.ScrapeConfigs {
			scrapeCfg.LabelValueLengthLimit = 25
		}
	})
}

// for all metric types, testLabel has empty value
const emptyLabelValuesTarget1 = `
# HELP test_gauge0 This is my gauge
# TYPE test_gauge0 gauge
test_gauge0{id="1",testLabel=""} 19

# HELP test_counter0 This is my counter
# TYPE test_counter0 counter
test_counter0{id="1",testLabel=""} 100

# HELP test_histogram0 This is my histogram
# TYPE test_histogram0 histogram
test_histogram0_bucket{id="1",testLabel="",le="0.1"} 1000
test_histogram0_bucket{id="1",testLabel="",le="0.5"} 1500
test_histogram0_bucket{id="1",testLabel="",le="1"} 2000
test_histogram0_bucket{id="1",testLabel="",le="+Inf"} 2500
test_histogram0_sum{id="1",testLabel=""} 5000
test_histogram0_count{id="1",testLabel=""} 2500

# HELP test_summary0 This is my summary
# TYPE test_summary0 summary
test_summary0{id="1",testLabel="",quantile="0.1"} 1
test_summary0{id="1",testLabel="",quantile="0.5"} 5
test_summary0{id="1",testLabel="",quantile="0.99"} 8
test_summary0_sum{id="1",testLabel=""} 5000
test_summary0_count{id="1",testLabel=""} 1000
`

func verifyEmptyLabelValuesTarget1(t *testing.T, td *testData, rms []pmetric.ResourceMetrics) {
	require.NotEmpty(t, rms, "At least one resource metric should be present")

	want := td.attributes
	metrics1 := rms[0].ScopeMetrics().At(0).Metrics()
	ts1 := getTS(metrics1)

	e1 := []metricExpectation{
		{
			"test_gauge0",
			pmetric.MetricTypeGauge,
			"",
			[]dataPointExpectation{
				{
					numberPointComparator: []numberPointComparator{
						compareTimestamp(ts1),
						compareDoubleValue(19),
						compareAttributes(map[string]string{"id": "1"}),
					},
				},
			},
			nil,
		},
		{
			"test_counter0",
			pmetric.MetricTypeSum,
			"",
			[]dataPointExpectation{
				{
					numberPointComparator: []numberPointComparator{
						compareTimestamp(ts1),
						compareDoubleValue(100),
						compareAttributes(map[string]string{"id": "1"}),
					},
				},
			},
			nil,
		},
		{
			"test_histogram0",
			pmetric.MetricTypeHistogram,
			"",
			[]dataPointExpectation{
				{
					histogramPointComparator: []histogramPointComparator{
						compareHistogramStartTimestamp(tsZero),
						compareHistogramTimestamp(ts1),
						compareHistogram(2500, 5000, []float64{0.1, 0.5, 1}, []uint64{1000, 500, 500, 500}),
						compareHistogramAttributes(map[string]string{"id": "1"}),
					},
				},
			},
			nil,
		},
		{
			"test_summary0",
			pmetric.MetricTypeSummary,
			"",
			[]dataPointExpectation{
				{
					summaryPointComparator: []summaryPointComparator{
						compareSummaryStartTimestamp(tsZero),
						compareSummaryTimestamp(ts1),
						compareSummary(1000, 5000, [][]float64{{0.1, 1}, {0.5, 5}, {0.99, 8}}),
						compareSummaryAttributes(map[string]string{"id": "1"}),
					},
				},
			},
			nil,
		},
	}
	doCompare(t, "scrape-empty-label-values-1", want, rms[0], e1)
}

// target has two time series for both gauge and counter, only one time series has a value for the label "testLabel"
const emptyLabelValuesTarget2 = `
# HELP test_gauge0 This is my gauge.
# TYPE test_gauge0 gauge
test_gauge0{id="1",testLabel=""} 19
test_gauge0{id="2",testLabel="foobar"} 2

# HELP test_counter0 This is my counter
# TYPE test_counter0 counter
test_counter0{id="1",testLabel=""} 100
test_counter0{id="2",testLabel="foobar"} 110
`

func verifyEmptyLabelValuesTarget2(t *testing.T, td *testData, rms []pmetric.ResourceMetrics) {
	require.NotEmpty(t, rms, "At least one resource metric should be present")

	want := td.attributes
	metrics1 := rms[0].ScopeMetrics().At(0).Metrics()
	ts1 := getTS(metrics1)

	e1 := []metricExpectation{
		{
			"test_gauge0",
			pmetric.MetricTypeGauge,
			"",
			[]dataPointExpectation{
				{
					numberPointComparator: []numberPointComparator{
						compareTimestamp(ts1),
						compareDoubleValue(19),
						compareAttributes(map[string]string{"id": "1"}),
					},
				},
				{
					numberPointComparator: []numberPointComparator{
						compareTimestamp(ts1),
						compareDoubleValue(2),
						compareAttributes(map[string]string{"id": "2", "testLabel": "foobar"}),
					},
				},
			},
			nil,
		},
		{
			"test_counter0",
			pmetric.MetricTypeSum,
			"",
			[]dataPointExpectation{
				{
					numberPointComparator: []numberPointComparator{
						compareTimestamp(ts1),
						compareDoubleValue(100),
						compareAttributes(map[string]string{"id": "1"}),
					},
				},
				{
					numberPointComparator: []numberPointComparator{
						compareTimestamp(ts1),
						compareDoubleValue(110),
						compareAttributes(map[string]string{"id": "2", "testLabel": "foobar"}),
					},
				},
			},
			nil,
		},
	}
	doCompare(t, "scrape-empty-label-values-2", want, rms[0], e1)
}

func TestEmptyLabelValues(t *testing.T) {
	targets := []*testData{
		{
			name: "target1",
			pages: []mockPrometheusResponse{
				{code: 200, data: emptyLabelValuesTarget1},
			},
			validateFunc: verifyEmptyLabelValuesTarget1,
		},
		{
			name: "target2",
			pages: []mockPrometheusResponse{
				{code: 200, data: emptyLabelValuesTarget2},
			},
			validateFunc: verifyEmptyLabelValuesTarget2,
		},
	}
	testComponent(t, targets, nil)
}

const honorLabelsTarget = `
# HELP test_gauge0 This is my gauge
# TYPE test_gauge0 gauge
test_gauge0{instance="hostname:8080",job="honor_labels_test",testLabel="value1"} 1
`

func verifyHonorLabelsFalse(t *testing.T, td *testData, rms []pmetric.ResourceMetrics) {
	want := td.attributes
	require.NotEmpty(t, rms, "At least one resource metric should be present")

	metrics1 := rms[0].ScopeMetrics().At(0).Metrics()
	ts1 := metrics1.At(0).Gauge().DataPoints().At(0).Timestamp()

	doCompare(t, "honor_labels_false", want, rms[0], []metricExpectation{
		{
			"test_gauge0",
			pmetric.MetricTypeGauge,
			"",
			[]dataPointExpectation{
				{
					numberPointComparator: []numberPointComparator{
						compareTimestamp(ts1),
						compareDoubleValue(1),
						// job and instance labels must be prefixed with "exported_"
						compareAttributes(map[string]string{"exported_job": "honor_labels_test", "exported_instance": "hostname:8080", "testLabel": "value1"}),
					},
				},
			},
			nil,
		},
	})
}

// for all scalar metric types there are no labels
const emptyLabelsTarget1 = `
# HELP test_gauge0 This is my gauge
# TYPE test_gauge0 gauge
test_gauge0 19

# HELP test_counter0 This is my counter
# TYPE test_counter0 counter
test_counter0 100
`

func verifyEmptyLabelsTarget1(t *testing.T, td *testData, rms []pmetric.ResourceMetrics) {
	require.NotEmpty(t, rms, "At least one resource metric should be present")

	want := td.attributes
	metrics1 := rms[0].ScopeMetrics().At(0).Metrics()
	ts1 := getTS(metrics1)

	e1 := []metricExpectation{
		{
			"test_gauge0",
			pmetric.MetricTypeGauge,
			"",
			[]dataPointExpectation{
				{
					numberPointComparator: []numberPointComparator{
						compareTimestamp(ts1),
						compareDoubleValue(19),
						compareAttributes(map[string]string{}),
					},
				},
			},
			nil,
		},
		{
			"test_counter0",
			pmetric.MetricTypeSum,
			"",
			[]dataPointExpectation{
				{
					numberPointComparator: []numberPointComparator{
						compareTimestamp(ts1),
						compareDoubleValue(100),
						compareAttributes(map[string]string{}),
					},
				},
			},
			nil,
		},
	}
	doCompare(t, "scrape-empty-labels-1", want, rms[0], e1)
}

func TestEmptyLabels(t *testing.T) {
	targets := []*testData{
		{
			name: "target1",
			pages: []mockPrometheusResponse{
				{code: 200, data: emptyLabelsTarget1},
			},
			validateFunc: verifyEmptyLabelsTarget1,
		},
	}
	testComponent(t, targets, nil)
}

func TestHonorLabelsFalseConfig(t *testing.T) {
	targets := []*testData{
		{
			name: "target1",
			pages: []mockPrometheusResponse{
				{code: 200, data: honorLabelsTarget},
			},
			validateFunc: verifyHonorLabelsFalse,
		},
	}

	testComponent(t, targets, nil)
}

func verifyHonorLabelsTrue(t *testing.T, td *testData, rms []pmetric.ResourceMetrics) {
	require.NotEmpty(t, rms, "At least one resource metric should be present")

	// job and instance label values should be honored from honorLabelsTarget
	expectedResourceAttributes := pcommon.NewMap()
	td.attributes.CopyTo(expectedResourceAttributes)
	expectedResourceAttributes.PutStr("service.name", "honor_labels_test")
	expectedResourceAttributes.PutStr("service.instance.id", "hostname:8080")

	expectedScrapeConfigAttributes := td.attributes

	// get the resource created for the scraped metric
	var resourceMetric pmetric.ResourceMetrics
	var scrapeConfigResourceMetrics pmetric.ResourceMetrics
	gotScrapeConfigMetrics, gotResourceMetrics := false, false
	for _, rm := range rms {
		serviceInstance, ok := rm.Resource().Attributes().Get("service.instance.id")
		require.True(t, ok)
		if serviceInstance.AsString() == "hostname:8080" {
			resourceMetric = rm
			gotResourceMetrics = true
		} else {
			scrapeConfigResourceMetrics = rm
			gotScrapeConfigMetrics = true
		}
		if gotResourceMetrics && gotScrapeConfigMetrics {
			break
		}
	}

	metrics1 := resourceMetric.ScopeMetrics().At(0).Metrics()
	ts1 := metrics1.At(0).Gauge().DataPoints().At(0).Timestamp()

	// check the scrape metrics of the resource created from the scrape config
	doCompare(t, "honor_labels_true", expectedScrapeConfigAttributes, scrapeConfigResourceMetrics, nil)

	// assert that the gauge metric has been retrieved correctly. This resource only contains the gauge and no scrape metrics,
	// so we directly check the gauge metric without the scrape metrics
	assertExpectedAttributes(t, expectedResourceAttributes, resourceMetric)
	assertExpectedMetrics(t, []metricExpectation{
		{
			"test_gauge0",
			pmetric.MetricTypeGauge,
			"",
			[]dataPointExpectation{
				{
					numberPointComparator: []numberPointComparator{
						compareTimestamp(ts1),
						compareDoubleValue(1),
						compareAttributes(map[string]string{"testLabel": "value1"}),
					},
				},
			},
			nil,
		},
	}, resourceMetric, false, true)
}

func TestHonorLabelsTrueConfig(t *testing.T) {
	targets := []*testData{
		{
			name: "honor_labels_test",
			pages: []mockPrometheusResponse{
				{code: 200, data: honorLabelsTarget},
			},
			validateFunc: verifyHonorLabelsTrue,
		},
	}

	testComponent(t, targets, nil, func(cfg *PromConfig) {
		// set label name limit in scrape_config
		for _, scrapeCfg := range cfg.ScrapeConfigs {
			scrapeCfg.HonorLabels = true
		}
	})
}

const targetRelabelJobInstance = `
# HELP jvm_memory_bytes_used Used bytes of a given JVM memory area.
# TYPE jvm_memory_bytes_used gauge
jvm_memory_bytes_used{area="heap"} 100
`

func TestRelabelJobInstance(t *testing.T) {
	targets := []*testData{
		{
			name:         "target1",
			relabeledJob: "not-target1",
			pages: []mockPrometheusResponse{
				{code: 200, data: targetRelabelJobInstance},
			},
			validateFunc:    verifyRelabelJobInstance,
			validateScrapes: true,
		},
	}

	testComponent(t, targets, nil, func(cfg *PromConfig) {
		for _, scrapeConfig := range cfg.ScrapeConfigs {
			scrapeConfig.MetricRelabelConfigs = []*relabel.Config{
				{
					// this config should replace the instance label with 'relabeled-instance'
					Action:      relabel.Replace,
					Regex:       relabel.MustNewRegexp("(.*)"),
					TargetLabel: "instance",
					Replacement: "relabeled-instance",
				},
				{
					// this config should replace the job label with 'not-target1'
					Action:      relabel.Replace,
					Regex:       relabel.MustNewRegexp("(.*)"),
					TargetLabel: "job",
					Replacement: "not-target1",
				},
			}
		}
	})
}

func verifyRelabelJobInstance(t *testing.T, td *testData, rms []pmetric.ResourceMetrics) {
	verifyNumValidScrapeResults(t, td, rms)
	require.NotEmpty(t, rms, "At least one resource metric should be present")

	wantAttributes := td.attributes
	wantAttributes.PutStr("service.name", "not-target1")
	wantAttributes.PutStr("service.instance.id", "relabeled-instance")

	metrics1 := rms[0].ScopeMetrics().At(0).Metrics()
	ts1 := metrics1.At(0).Gauge().DataPoints().At(0).Timestamp()

	// directly assert the expected attributes and the expected metrics,
	// as the scrape metrics which are checked within the doCompare function
	// are not included in this resourceMetric, which only contains the relabeled
	// metrics
	assertExpectedAttributes(t, wantAttributes, rms[0])
	assertExpectedMetrics(t, []metricExpectation{
		{
			"jvm_memory_bytes_used",
			pmetric.MetricTypeGauge,
			"",
			[]dataPointExpectation{
				{
					numberPointComparator: []numberPointComparator{
						compareTimestamp(ts1),
						compareDoubleValue(100),
						compareAttributes(map[string]string{"area": "heap"}),
					},
				},
			},
			nil,
		},
	}, rms[0], false, true)
}

const targetResourceAttsInTargetInfo = `
# HELP jvm_memory_bytes_used Used bytes of a given JVM memory area.
# TYPE jvm_memory_bytes_used gauge
jvm_memory_bytes_used{area="heap"} 100
# HELP target_info has the resource attributes
# TYPE target_info gauge
target_info{foo="bar", team="infra"} 1
`

func TestTargetInfoResourceAttributes(t *testing.T) {
	targets := []*testData{
		{
			name: "target1",
			pages: []mockPrometheusResponse{
				{code: 200, data: targetResourceAttsInTargetInfo},
			},
			validateFunc: verifyTargetInfoResourceAttributes,
		},
	}

	testComponent(t, targets, nil)
}

func verifyTargetInfoResourceAttributes(t *testing.T, td *testData, rms []pmetric.ResourceMetrics) {
	verifyNumValidScrapeResults(t, td, rms)
	require.NotEmpty(t, rms, "At least one resource metric should be present")

	wantAttributes := td.attributes
	wantAttributes.PutStr("foo", "bar")
	wantAttributes.PutStr("team", "infra")

	metrics1 := rms[0].ScopeMetrics().At(0).Metrics()
	ts1 := metrics1.At(0).Gauge().DataPoints().At(0).Timestamp()
	doCompare(t, "relabel-job-instance", wantAttributes, rms[0], []metricExpectation{
		{
			"jvm_memory_bytes_used",
			pmetric.MetricTypeGauge,
			"",
			[]dataPointExpectation{
				{
					numberPointComparator: []numberPointComparator{
						compareTimestamp(ts1),
						compareDoubleValue(100),
						compareAttributes(map[string]string{"area": "heap"}),
					},
				},
			},
			nil,
		},
	})
}

const targetScopeAttributesFromMetricLabels = `
# HELP jvm_memory_bytes_used Used bytes of a given JVM memory area.
# TYPE jvm_memory_bytes_used gauge
jvm_memory_bytes_used{area="heap", otel_scope_name="scope.with.attributes", otel_scope_version="v1.5.0", otel_scope_schema_url="https://opentelemetry.io/schemas/1.21.0", otel_scope_animal="bear"} 100
jvm_memory_bytes_used{area="nonheap", otel_scope_name="scope.with.attributes", otel_scope_version="v1.5.0", otel_scope_schema_url="https://opentelemetry.io/schemas/1.21.0", otel_scope_animal="fox"} 101
`

const targetScopeInfoAndMetricLabels = `
# HELP jvm_memory_bytes_used Used bytes of a given JVM memory area.
# TYPE jvm_memory_bytes_used gauge
jvm_memory_bytes_used{area="heap", otel_scope_name="scope.with.metric.labels", otel_scope_version="v1.5.0", otel_scope_schema_url="https://opentelemetry.io/schemas/1.21.0", otel_scope_animal="bear"} 100
jvm_memory_bytes_used{area="nonheap", otel_scope_name="scope.with.metric.labels", otel_scope_version="v1.5.0", otel_scope_schema_url="https://opentelemetry.io/schemas/1.21.0", otel_scope_animal="fox"} 101
jvm_memory_bytes_used{area="oldstyle", otel_scope_name="scope.with.info", otel_scope_version="v2.0.0"} 102
# TYPE otel_scope_info gauge
otel_scope_info{animal="rabbit", otel_scope_name="scope.with.info", otel_scope_version="v2.0.0"} 1
`

func TestScopeAttributeLabels(t *testing.T) {
	targets := []*testData{
		{
			name: "target1",
			pages: []mockPrometheusResponse{
				{code: 200, data: targetScopeAttributesFromMetricLabels},
			},
			validateFunc: verifyScopeAttributeLabels,
		},
	}

	testComponent(t, targets, nil)
}

func TestScopeInfoMetricIgnored(t *testing.T) {
	targets := []*testData{
		{
			name: "target1",
			pages: []mockPrometheusResponse{
				{code: 200, data: targetScopeInfoAndMetricLabels},
			},
			validateFunc: verifyScopeInfoMetricIgnored,
		},
	}

	testComponent(t, targets, nil)
}

func verifyScopeAttributeLabels(t *testing.T, td *testData, rms []pmetric.ResourceMetrics) {
	verifyNumValidScrapeResults(t, td, rms)
	require.NotEmpty(t, rms, "At least one resource metric should be present")

	sms := rms[0].ScopeMetrics()
	filtered := make([]pmetric.ScopeMetrics, 0, sms.Len())
	for i := 0; i < sms.Len(); i++ {
		sm := sms.At(i)
		if sm.Scope().Name() == "scope.with.attributes" {
			filtered = append(filtered, sm)
		}
	}
	require.Len(t, filtered, 2, "Two scope metrics should be present for scope.with.attributes")
	animals := map[string]pmetric.ScopeMetrics{}
	for _, sm := range filtered {
		require.Equal(t, "scope.with.attributes", sm.Scope().Name())
		require.Equal(t, "v1.5.0", sm.Scope().Version())
		require.Equal(t, "https://opentelemetry.io/schemas/1.21.0", sm.SchemaUrl())
		require.Equal(t, 1, sm.Scope().Attributes().Len())

		animalValue, found := sm.Scope().Attributes().Get("animal")
		require.True(t, found)
		animals[animalValue.Str()] = sm

		require.Equal(t, 1, sm.Metrics().Len())
		dp := sm.Metrics().At(0).Gauge().DataPoints().At(0)
		require.Equal(t, 1, dp.Attributes().Len())
		_, found = dp.Attributes().Get("area")
		require.True(t, found)
		_, found = dp.Attributes().Get("otel_scope_animal")
		require.False(t, found)
	}

	require.Contains(t, animals, "bear")
	require.Contains(t, animals, "fox")
}

func verifyScopeInfoMetricIgnored(t *testing.T, td *testData, rms []pmetric.ResourceMetrics) {
	verifyNumValidScrapeResults(t, td, rms)
	require.NotEmpty(t, rms, "At least one resource metric should be present")

	sms := rms[0].ScopeMetrics()
	metricLabelScopes := make([]pmetric.ScopeMetrics, 0, sms.Len())
	var scopeInfoScope pmetric.ScopeMetrics
	for i := 0; i < sms.Len(); i++ {
		sm := sms.At(i)
		switch sm.Scope().Name() {
		case "scope.with.metric.labels":
			metricLabelScopes = append(metricLabelScopes, sm)
		case "scope.with.info":
			scopeInfoScope = sm
		}
	}

	require.Len(t, metricLabelScopes, 2, "Two scope metrics should be present for scope.with.metric.labels")
	animals := map[string]pmetric.ScopeMetrics{}
	for _, sm := range metricLabelScopes {
		require.Equal(t, "scope.with.metric.labels", sm.Scope().Name())
		require.Equal(t, "v1.5.0", sm.Scope().Version())
		require.Equal(t, "https://opentelemetry.io/schemas/1.21.0", sm.SchemaUrl())
		require.Equal(t, 1, sm.Scope().Attributes().Len())

		animalValue, found := sm.Scope().Attributes().Get("animal")
		require.True(t, found)
		animals[animalValue.Str()] = sm

		require.Equal(t, 1, sm.Metrics().Len())
		dp := sm.Metrics().At(0).Gauge().DataPoints().At(0)
		require.Equal(t, 1, dp.Attributes().Len())
		_, found = dp.Attributes().Get("area")
		require.True(t, found)
		_, found = dp.Attributes().Get("otel_scope_animal")
		require.False(t, found)
	}

	require.Contains(t, animals, "bear")
	require.Contains(t, animals, "fox")

	require.Equal(t, "scope.with.info", scopeInfoScope.Scope().Name())
	require.Equal(t, "v2.0.0", scopeInfoScope.Scope().Version())
	require.Equal(t, 0, scopeInfoScope.Scope().Attributes().Len())
	require.Equal(t, 2, scopeInfoScope.Metrics().Len())

	scopeMetricsByName := make(map[string]pmetric.Metric, scopeInfoScope.Metrics().Len())
	for i := 0; i < scopeInfoScope.Metrics().Len(); i++ {
		metric := scopeInfoScope.Metrics().At(i)
		scopeMetricsByName[metric.Name()] = metric
	}

	oldStyleMetric, found := scopeMetricsByName["jvm_memory_bytes_used"]
	require.True(t, found)
	dp := oldStyleMetric.Gauge().DataPoints().At(0)
	require.Equal(t, 1, dp.Attributes().Len())
	_, found = dp.Attributes().Get("area")
	require.True(t, found)

	// otel_scope_info is not used for scope attribute extraction and passes through as a regular metric
	scopeInfoMetric, found := scopeMetricsByName["otel_scope_info"]
	require.True(t, found)
	dp = scopeInfoMetric.Gauge().DataPoints().At(0)
	require.Equal(t, 1, dp.Attributes().Len())
	animal, found := dp.Attributes().Get("animal")
	require.True(t, found)
	require.Equal(t, "rabbit", animal.Str())
}

func TestUseTargetURLForServerAddressWithRelabeling(t *testing.T) {
	tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(targetRelabelJobInstance))
	}))
	t.Cleanup(tlsSrv.Close)

	tlsURL, err := url.Parse(tlsSrv.URL)
	require.NoError(t, err)

	yamlCfg := fmt.Sprintf(`
scrape_configs:
  - job_name: target1
    scrape_interval: 100ms
    scheme: http
    tls_config:
      insecure_skip_verify: true
    static_configs:
      - targets: [%q]
    relabel_configs:
      - action: replace
        regex: (.*)
        target_label: instance
        replacement: logical-instance-1
      - action: replace
        regex: (.*)
        target_label: __scheme__
        replacement: https
`, tlsURL.Host)

	tests := []struct {
		name           string
		enabled        bool
		wantAttributes map[string]any
	}{
		{
			name:    "feature gate enabled (default)",
			enabled: true,
			wantAttributes: map[string]any{
				"service.name":        "target1",
				"service.instance.id": "logical-instance-1",
				"server.port":         tlsURL.Port(),
				"url.scheme":          "https",
			},
		},
		{
			name:    "feature gate disabled",
			enabled: false,
			wantAttributes: map[string]any{
				"service.name":        "target1",
				"service.instance.id": "logical-instance-1",
				"server.address":      "logical-instance-1",
				"server.port":         "",
				"url.scheme":          "http",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			prev := metadata.ReceiverPrometheusUseTargetURLForServerAddressFeatureGate.IsEnabled()
			require.NoError(t, featuregate.GlobalRegistry().Set(metadata.ReceiverPrometheusUseTargetURLForServerAddressFeatureGate.ID(), tt.enabled))
			t.Cleanup(func() {
				require.NoError(t, featuregate.GlobalRegistry().Set(metadata.ReceiverPrometheusUseTargetURLForServerAddressFeatureGate.ID(), prev))
			})

			pCfg, err := promcfg.Load(yamlCfg, promslog.NewNopLogger())
			require.NoError(t, err)

			cms := newSignalingSink(1)
			set := receivertest.NewNopSettings(metadata.Type)
			_ = newTestReceiverSettingsConsumer(t, &Config{
				PrometheusConfig: (*PromConfig)(pCfg),
				skipOffsetting:   true,
			}, set, cms)

			cms.Wait(t, 10*time.Second)

			var validRM pmetric.ResourceMetrics
			require.Eventually(t, func() bool {
				for _, md := range cms.AllMetrics() {
					rms := md.ResourceMetrics()
					for i := 0; i < rms.Len(); i++ {
						if isValidScrape(rms.At(i)) {
							validRM = rms.At(i)
							return true
						}
					}
				}
				return false
			}, 10*time.Second, 20*time.Millisecond)

			attrs := validRM.Resource().Attributes()
			require.Equal(t, tt.wantAttributes, attrs.AsRaw())
		})
	}
}

func TestEmitServerPortAsInt(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(targetRelabelJobInstance))
	}))
	t.Cleanup(srv.Close)

	srvURL, err := url.Parse(srv.URL)
	require.NoError(t, err)
	wantPort, err := strconv.ParseInt(srvURL.Port(), 10, 64)
	require.NoError(t, err)

	tests := []struct {
		name           string
		useTargetURL   bool
		relabelConfigs string
		wantAttrs      map[string]any
		wantPortExists bool
		wantPort       int64
	}{
		{
			name:         "legacy instance path emits numeric server.port as int",
			useTargetURL: false,
			wantAttrs: map[string]any{
				"service.name":        "target1",
				"service.instance.id": srvURL.Host,
				"server.port":         wantPort,
				"url.scheme":          "http",
			},
			wantPortExists: true,
			wantPort:       wantPort,
		},
		{
			name:         "legacy instance path omits server.port when instance has no port",
			useTargetURL: false,
			relabelConfigs: `
    relabel_configs:
      - action: replace
        regex: (.*)
        target_label: instance
        replacement: logical-instance-1`,
			wantAttrs: map[string]any{
				"service.name":        "target1",
				"service.instance.id": "logical-instance-1",
				"server.address":      "logical-instance-1",
				"url.scheme":          "http",
			},
			wantPortExists: false,
		},
		{
			name:         "target URL path emits scraped server.port as int even when instance is relabeled",
			useTargetURL: true,
			relabelConfigs: `
    relabel_configs:
      - action: replace
        regex: (.*)
        target_label: instance
        replacement: logical-instance-1`,
			wantAttrs: map[string]any{
				"service.name":        "target1",
				"service.instance.id": "logical-instance-1",
				"server.port":         wantPort,
				"url.scheme":          "http",
			},
			wantPortExists: true,
			wantPort:       wantPort,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Cleanup(testutil.SetFeatureGateForTest(t, metadata.ReceiverPrometheusEmitServerPortAsIntFeatureGate, true))
			t.Cleanup(testutil.SetFeatureGateForTest(t, metadata.ReceiverPrometheusUseTargetURLForServerAddressFeatureGate, tt.useTargetURL))

			yamlCfg := fmt.Sprintf(`
scrape_configs:
  - job_name: target1
    scrape_interval: 100ms
    static_configs:
      - targets: [%q]%s
`, srvURL.Host, tt.relabelConfigs)

			pCfg, err := promcfg.Load(yamlCfg, promslog.NewNopLogger())
			require.NoError(t, err)

			cms := newSignalingSink(1)
			set := receivertest.NewNopSettings(metadata.Type)
			_ = newTestReceiverSettingsConsumer(t, &Config{
				PrometheusConfig: (*PromConfig)(pCfg),
				skipOffsetting:   true,
			}, set, cms)

			cms.Wait(t, 10*time.Second)

			var validRM pmetric.ResourceMetrics
			require.Eventually(t, func() bool {
				for _, md := range cms.AllMetrics() {
					rms := md.ResourceMetrics()
					for i := 0; i < rms.Len(); i++ {
						if isValidScrape(rms.At(i)) {
							validRM = rms.At(i)
							return true
						}
					}
				}
				return false
			}, 10*time.Second, 20*time.Millisecond)

			attrs := validRM.Resource().Attributes()
			require.Equal(t, tt.wantAttrs, attrs.AsRaw())

			portVal, ok := attrs.Get("server.port")
			require.Equal(t, tt.wantPortExists, ok)
			if tt.wantPortExists {
				require.Equal(t, pcommon.ValueTypeInt, portVal.Type())
				require.Equal(t, tt.wantPort, portVal.Int())
			}
		})
	}
}
