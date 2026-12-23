// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package parser

import (
	"errors"
	"net"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/otel/attribute"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/coreinternal/metricstestutil"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/expohisto/mapping/logarithm"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/statsdreceiver/protocol"
)

func Test_ParseMessageToMetric(t *testing.T) {
	tests := []struct {
		name       string
		input      string
		wantMetric statsDMetric
		err        error
	}{
		{
			name:  "empty input string",
			input: "",
			err:   errors.New("invalid message format: "),
		},
		{
			name:  "missing metric value",
			input: "test.metric|c",
			err:   errors.New("invalid <name>:<value> format: test.metric"),
		},
		{
			name:  "empty metric name",
			input: ":42|c",
			err:   errors.New("empty metric name"),
		},
		{
			name:  "empty metric value",
			input: "test.metric:|c",
			err:   errors.New("empty metric value"),
		},
		{
			name:  "invalid sample rate value",
			input: "test.metric:42|c|@1.0a",
			err:   errors.New("parse sample rate: 1.0a"),
		},
		{
			name:  "invalid tag format",
			input: "test.metric:42|c|#:val1",
			err:   errors.New("invalid tag format: \":val1\""),
		},
		{
			name:  "unrecognized message part",
			input: "test.metric:42|c|$extra",
			err:   errors.New("unrecognized message part: $extra"),
		},
		{
			name:  "integer counter with no tags",
			input: "test.metric:42|c|#",
			wantMetric: testStatsDMetric(
				"test.metric",
				42,
				false,
				"c", 0, nil, nil, 0,
			),
		},
		{
			name:  "integer counter with empty tags",
			input: "test.metric:42|c|#,,,",
			wantMetric: testStatsDMetric(
				"test.metric",
				42,
				false,
				"c", 0, nil, nil, 0,
			),
		},
		{
			name:  "counter with empty tag entries before valid tags",
			input: "test.metric:42|c|#,,layer:gateway,component:scoring",
			wantMetric: testStatsDMetric(
				"test.metric",
				42,
				false,
				"c",
				0,
				[]string{"layer", "component"},
				[]string{"gateway", "scoring"},
				0,
			),
		},
		{
			name:  "integer counter",
			input: "test.metric:42|c",
			wantMetric: testStatsDMetric(
				"test.metric",
				42,
				false,
				"c", 0, nil, nil, 0,
			),
		},
		{
			name:  "invalid  counter metric value",
			input: "test.metric:42.abc|c",
			err:   errors.New("parse metric value string: 42.abc"),
		},
		{
			name:  "unhandled metric type",
			input: "test.metric:42|unhandled_type",
			err:   errors.New("unsupported metric type: unhandled_type"),
		},
		{
			name:  "counter metric with sample rate and tag",
			input: "test.metric:42|c|@0.1|#key:value",
			wantMetric: testStatsDMetric(
				"test.metric",
				42,
				false,
				"c",
				0.1,
				[]string{"key"},
				[]string{"value"},
				0,
			),
		},
		{
			name:  "counter metric with container ID",
			input: "test.metric:42|c|#key:value|c:abc123",
			wantMetric: testStatsDMetric(
				"test.metric",
				42,
				false,
				"c",
				0,
				[]string{"key", "container.id"},
				[]string{"value", "abc123"},
				0,
			),
		},
		{
			name:  "counter metric with timestamp",
			input: "test.metric:42|c|T1656581400",
			wantMetric: testStatsDMetric(
				"test.metric",
				42,
				false,
				"c",
				0,
				nil,
				nil,
				1656581400000000000, // Transformed to nanoseconds
			),
		},
		{
			name:  "distribution metric with external data",
			input: "test.metric:42|d|#key:value|e:it-false,cn-nginx-webserver,pu-75a2b6d5-3949-4afb-ad0d-92ff0674e759",
			wantMetric: testStatsDMetric(
				"test.metric",
				42,
				false,
				"d",
				0,
				[]string{"key"},
				[]string{"value"},
				0,
			),
		},
		{
			name:  "counter metric with empty external data",
			input: "test.metric:42|c|e:",
			wantMetric: testStatsDMetric(
				"test.metric",
				42,
				false,
				"c", 0, nil, nil, 0,
			),
		},
		{
			name:  "counter metric with cardinality",
			input: "test.metric:42|c|#key:value|card:low",
			wantMetric: testStatsDMetric(
				"test.metric",
				42,
				false,
				"c",
				0,
				[]string{"key"},
				[]string{"value"},
				0,
			),
		},
		{
			name:  "counter metric with container ID, external data and cardinality",
			input: "test.metric:42|c|@0.1|#key:value|c:abc123|e:it-false,cn-nginx-webserver,pu-75a2b6d5-3949-4afb-ad0d-92ff0674e759|card:orchestrator",
			wantMetric: testStatsDMetric(
				"test.metric",
				42,
				false,
				"c",
				0.1,
				[]string{"key", "container.id"},
				[]string{"value", "abc123"},
				0,
			),
		},
		{
			name:  "counter metric with sample rate(not divisible) and tag",
			input: "test.metric:42|c|@0.8|#key:value",
			wantMetric: testStatsDMetric(
				"test.metric",
				42,
				false,
				"c",
				0.8,
				[]string{"key"},
				[]string{"value"},
				0,
			),
		},
		{
			name:  "counter metric with sample rate(not divisible) and two tags",
			input: "test.metric:42|c|@0.8|#key:value,key2:value2",
			wantMetric: testStatsDMetric(
				"test.metric",
				42,
				false,
				"c",
				0.8,
				[]string{"key", "key2"},
				[]string{"value", "value2"},
				0,
			),
		},
		{
			name:  "double gauge",
			input: "test.metric:42.0|g",
			wantMetric: testStatsDMetric(
				"test.metric",
				42,
				false,
				"g", 0, nil, nil, 0,
			),
		},
		{
			name:  "int gauge",
			input: "test.metric:42|g",
			wantMetric: testStatsDMetric(
				"test.metric",
				42,
				false,
				"g", 0, nil, nil, 0,
			),
		},
		{
			name:  "invalid gauge metric value",
			input: "test.metric:42.abc|g",
			err:   errors.New("parse metric value string: 42.abc"),
		},
		{
			name:  "gauge metric with sample rate and tag",
			input: "test.metric:11|g|@0.1|#key:value",
			wantMetric: testStatsDMetric(
				"test.metric",
				11,
				false,
				"g",
				0.1,
				[]string{"key"},
				[]string{"value"},
				0,
			),
		},
		{
			name:  "gauge metric with sample rate and two tags",
			input: "test.metric:11|g|@0.8|#key:value,key2:value2",
			wantMetric: testStatsDMetric(
				"test.metric",
				11,
				false,
				"g",
				0.8,
				[]string{"key", "key2"},
				[]string{"value", "value2"},
				0,
			),
		},
		{
			name:  "gauge metric with timestamp",
			input: "test.metric:11|g|T1656581400",
			wantMetric: testStatsDMetric(
				"test.metric",
				11,
				false,
				"g",
				0,
				nil,
				nil,
				1656581400000000000, // Transformed to nanoseconds
			),
		},
		{
			name:  "double gauge plus",
			input: "test.metric:+42.0|g",
			wantMetric: testStatsDMetric(
				"test.metric",
				42,
				true,
				"g", 0, nil, nil, 0,
			),
		},
		{
			name:  "double gauge minus",
			input: "test.metric:-42.0|g",
			wantMetric: testStatsDMetric(
				"test.metric",
				-42,
				true,
				"g", 0, nil, nil, 0,
			),
		},
		{
			name:  "int gauge plus",
			input: "test.metric:+42|g",
			wantMetric: testStatsDMetric(
				"test.metric",
				42,
				true,
				"g", 0, nil, nil, 0,
			),
		},
		{
			name:  "int gauge minus",
			input: "test.metric:-42|g",
			wantMetric: testStatsDMetric(
				"test.metric",
				-42,
				true,
				"g", 0, nil, nil, 0,
			),
		},
		{
			name:  "invalid histogram metric value",
			input: "test.metric:42.abc|h",
			err:   errors.New("parse metric value string: 42.abc"),
		},
		{
			name:  "invalid histogram with timestamp",
			input: "test.metric:42|h|T1656581400",
			err:   errors.New("only GAUGE and COUNT metrics support a timestamp"),
		},
		{
			name:  "int timer",
			input: "test.metric:-42|ms",
			wantMetric: testStatsDMetric(
				"test.metric",
				-42,
				true,
				"ms", 0, nil, nil, 0,
			),
		},
		{
			name:  "int histogram",
			input: "test.metric:42|h",
			wantMetric: testStatsDMetric(
				"test.metric",
				42,
				false,
				"h", 0, nil, nil, 0,
			),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseMessageToMetric(tt.input, false, false)

			if tt.err != nil {
				assert.Equal(t, tt.err, err)
			} else {
				assert.NoError(t, err)
				assert.Equal(t, tt.wantMetric, got)
			}
		})
	}
}

func Test_ParseMessageToMetricWithMetricType(t *testing.T) {
	tests := []struct {
		name       string
		input      string
		wantMetric statsDMetric
		err        error
	}{
		{
			name:  "integer counter",
			input: "test.metric:42|c",
			wantMetric: testStatsDMetric(
				"test.metric",
				42,
				false,
				"c", 0,
				[]string{"metric_type"},
				[]string{"counter"},
				0,
			),
		},
		{
			name:  "counter metric with sample rate and tag",
			input: "test.metric:42|c|@0.1|#key:value",
			wantMetric: testStatsDMetric(
				"test.metric",
				42,
				false,
				"c",
				0.1,
				[]string{"key", "metric_type"},
				[]string{"value", "counter"},
				0,
			),
		},
		{
			name:  "counter metric with sample rate(not divisible) and tag",
			input: "test.metric:42|c|@0.8|#key:value",
			wantMetric: testStatsDMetric(
				"test.metric",
				42,
				false,
				"c",
				0.8,
				[]string{"key", "metric_type"},
				[]string{"value", "counter"},
				0,
			),
		},
		{
			name:  "counter metric with sample rate(not divisible) and two tags",
			input: "test.metric:42|c|@0.8|#key:value,key2:value2",
			wantMetric: testStatsDMetric(
				"test.metric",
				42,
				false,
				"c",
				0.8,
				[]string{"key", "key2", "metric_type"},
				[]string{"value", "value2", "counter"},
				0,
			),
		},
		{
			name:  "double gauge",
			input: "test.metric:42.0|g",
			wantMetric: testStatsDMetric(
				"test.metric",
				42,
				false,
				"g", 0,
				[]string{"metric_type"},
				[]string{"gauge"},
				0,
			),
		},
		{
			name:  "int gauge",
			input: "test.metric:42|g",
			wantMetric: testStatsDMetric(
				"test.metric",
				42,
				false,
				"g", 0,
				[]string{"metric_type"},
				[]string{"gauge"},
				0,
			),
		},
		{
			name:  "invalid gauge metric value",
			input: "test.metric:42.abc|g",
			err:   errors.New("parse metric value string: 42.abc"),
		},
		{
			name:  "gauge metric with sample rate and tag",
			input: "test.metric:11|g|@0.1|#key:value",
			wantMetric: testStatsDMetric(
				"test.metric",
				11,
				false,
				"g",
				0.1,
				[]string{"key", "metric_type"},
				[]string{"value", "gauge"},
				0,
			),
		},
		{
			name:  "gauge metric with sample rate and two tags",
			input: "test.metric:11|g|@0.8|#key:value,key2:value2",
			wantMetric: testStatsDMetric(
				"test.metric",
				11,
				false,
				"g",
				0.8,
				[]string{"key", "key2", "metric_type"},
				[]string{"value", "value2", "gauge"},
				0,
			),
		},
		{
			name:  "double gauge plus",
			input: "test.metric:+42.0|g",
			wantMetric: testStatsDMetric(
				"test.metric",
				42,
				true,
				"g", 0,
				[]string{"metric_type"},
				[]string{"gauge"},
				0,
			),
		},
		{
			name:  "double gauge minus",
			input: "test.metric:-42.0|g",
			wantMetric: testStatsDMetric(
				"test.metric",
				-42,
				true,
				"g", 0,
				[]string{"metric_type"},
				[]string{"gauge"},
				0,
			),
		},
		{
			name:  "int gauge plus",
			input: "test.metric:+42|g",
			wantMetric: testStatsDMetric(
				"test.metric",
				42,
				true,
				"g", 0,
				[]string{"metric_type"},
				[]string{"gauge"},
				0,
			),
		},
		{
			name:  "int gauge minus",
			input: "test.metric:-42|g",
			wantMetric: testStatsDMetric(
				"test.metric",
				-42,
				true,
				"g", 0,
				[]string{"metric_type"},
				[]string{"gauge"},
				0,
			),
		},
		{
			name:  "int timer",
			input: "test.metric:-42|ms",
			wantMetric: testStatsDMetric(
				"test.metric",
				-42,
				true,
				"ms", 0,
				[]string{"metric_type"},
				[]string{"timing"},
				0,
			),
		},
		{
			name:  "int histogram",
			input: "test.metric:42|h",
			wantMetric: testStatsDMetric(
				"test.metric",
				42,
				false,
				"h", 0,
				[]string{"metric_type"},
				[]string{"histogram"},
				0,
			),
		},
		{
			name:  "int distribution",
			input: "test.metric:42|d",
			wantMetric: testStatsDMetric(
				"test.metric",
				42,
				false,
				"d", 0,
				[]string{"metric_type"},
				[]string{"distribution"},
				0,
			),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseMessageToMetric(tt.input, true, false)

			if tt.err != nil {
				assert.Equal(t, tt.err, err)
			} else {
				assert.NoError(t, err)
				assert.Equal(t, tt.wantMetric, got)
			}
		})
	}
}

func Test_ParseMessageToMetricWithSimpleTags(t *testing.T) {
	tests := []struct {
		name       string
		input      string
		wantMetric statsDMetric
		err        error
	}{
		{
			name:  "counter metric with sample rate and (dimensional) tag",
			input: "test.metric:42|c|@0.1|#key:value",
			wantMetric: testStatsDMetric(
				"test.metric",
				42,
				false,
				"c",
				0.1,
				[]string{"key"},
				[]string{"value"},
				0,
			),
		},
		{
			name:  "counter metric with sample rate and (simple) tag",
			input: "test.metric:42|c|@0.1|#key",
			wantMetric: testStatsDMetric(
				"test.metric",
				42,
				false,
				"c",
				0.1,
				[]string{"key"},
				[]string{""},
				0,
			),
		},
		{
			name:  "counter metric with sample rate and two (simple) tags",
			input: "test.metric:42|c|@0.1|#key,key2",
			wantMetric: testStatsDMetric(
				"test.metric",
				42,
				false,
				"c",
				0.1,
				[]string{"key", "key2"},
				[]string{"", ""},
				0,
			),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseMessageToMetric(tt.input, false, true)

			if tt.err != nil {
				assert.Equal(t, tt.err, err)
			} else {
				assert.NoError(t, err)
				assert.Equal(t, tt.wantMetric, got)
			}
		})
	}
}

func testStatsDMetric(
	name string, asFloat float64,
	addition bool, metricType MetricType,
	sampleRate float64, labelKeys []string,
	labelValue []string, timestamp uint64,
) statsDMetric {
	if len(labelKeys) > 0 {
		var kvs []attribute.KeyValue
		for n, k := range labelKeys {
			kvs = append(kvs, attribute.String(k, labelValue[n]))
		}
		return statsDMetric{
			description: statsDMetricDescription{
				name:       name,
				metricType: metricType,
				attrs:      attribute.NewSet(kvs...),
			},
			asFloat:    asFloat,
			addition:   addition,
			unit:       "",
			sampleRate: sampleRate,
			timestamp:  timestamp,
		}
	}
	return statsDMetric{
		description: statsDMetricDescription{
			name:       name,
			metricType: metricType,
		},
		asFloat:    asFloat,
		addition:   addition,
		unit:       "",
		sampleRate: sampleRate,
		timestamp:  timestamp,
	}
}

func testDescription(name string, metricType MetricType, keys, values []string) statsDMetricDescription {
	var kvs []attribute.KeyValue
	for n, k := range keys {
		kvs = append(kvs, attribute.String(k, values[n]))
	}
	return statsDMetricDescription{
		name:       name,
		metricType: metricType,
		attrs:      attribute.NewSet(kvs...),
	}
}

func TestStatsDParser_Aggregate(t *testing.T) {
	timeNowFunc = func() time.Time {
		return time.Unix(711, 0)
	}

	tests := []struct {
		name             string
		input            []string
		expectedGauges   map[statsDMetricDescription]pmetric.ScopeMetrics
		expectedCounters map[statsDMetricDescription]pmetric.ScopeMetrics
		expectedTimer    []pmetric.ScopeMetrics
		err              error
	}{
		{
			name: "parsedMetric error: empty metric value",
			input: []string{
				"test.metric:|c",
			},
			err: errors.New("empty metric value"),
		},
		{
			name: "parsedMetric error: empty metric name",
			input: []string{
				":42|c",
			},
			err: errors.New("empty metric name"),
		},
		{
			name: "gauge plus",
			input: []string{
				"statsdTestMetric1:1|g|#mykey:myvalue",
				"statsdTestMetric2:2|g|#mykey:myvalue",
				"statsdTestMetric1:+1|g|#mykey:myvalue",
				"statsdTestMetric1:+100|g|#mykey:myvalue",
				"statsdTestMetric1:+10000|g|#mykey:myvalue",
				"statsdTestMetric2:+5|g|#mykey:myvalue",
				"statsdTestMetric2:+500|g|#mykey:myvalue",
			},
			expectedGauges: map[statsDMetricDescription]pmetric.ScopeMetrics{
				testDescription("statsdTestMetric1", "g",
					[]string{"mykey"}, []string{"myvalue"}): buildGaugeMetric(
					testStatsDMetric(
						"statsdTestMetric1",
						10102,
						false,
						"g",
						0,
						[]string{"mykey"},
						[]string{"myvalue"},
						0,
					), time.Unix(711, 0),
				),
				testDescription("statsdTestMetric2", "g",
					[]string{"mykey"}, []string{"myvalue"}): buildGaugeMetric(
					testStatsDMetric(
						"statsdTestMetric2",
						507,
						false,
						"g",
						0,
						[]string{"mykey"},
						[]string{"myvalue"},
						0,
					), time.Unix(711, 0),
				),
			},
			expectedCounters: map[statsDMetricDescription]pmetric.ScopeMetrics{},
		},
		{
			name: "gauge minus",
			input: []string{
				"statsdTestMetric1:5000|g|#mykey:myvalue",
				"statsdTestMetric2:10|g|#mykey:myvalue",
				"statsdTestMetric1:-1|g|#mykey:myvalue",
				"statsdTestMetric2:-5|g|#mykey:myvalue",
				"statsdTestMetric1:-1|g|#mykey:myvalue",
				"statsdTestMetric1:-1|g|#mykey:myvalue",
				"statsdTestMetric1:-10|g|#mykey:myvalue",
				"statsdTestMetric1:-1|g|#mykey:myvalue",
				"statsdTestMetric1:-100|g|#mykey:myvalue",
				"statsdTestMetric1:-1|g|#mykey:myvalue",
			},
			expectedGauges: map[statsDMetricDescription]pmetric.ScopeMetrics{
				testDescription("statsdTestMetric1", "g",
					[]string{"mykey"}, []string{"myvalue"}): buildGaugeMetric(
					testStatsDMetric(
						"statsdTestMetric1",
						4885,
						false,
						"g",
						0,
						[]string{"mykey"},
						[]string{"myvalue"},
						0,
					), time.Unix(711, 0),
				),
				testDescription("statsdTestMetric2", "g",
					[]string{"mykey"}, []string{"myvalue"}): buildGaugeMetric(
					testStatsDMetric(
						"statsdTestMetric2",
						5,
						false,
						"g",
						0,
						[]string{"mykey"},
						[]string{"myvalue"},
						0,
					), time.Unix(711, 0),
				),
			},
			expectedCounters: map[statsDMetricDescription]pmetric.ScopeMetrics{},
		},
		{
			name: "gauge plus and minus",
			input: []string{
				"statsdTestMetric1:5000|g|#mykey:myvalue",
				"statsdTestMetric1:4000|g|#mykey:myvalue",
				"statsdTestMetric1:+500|g|#mykey:myvalue",
				"statsdTestMetric1:-400|g|#mykey:myvalue",
				"statsdTestMetric1:+2|g|#mykey:myvalue",
				"statsdTestMetric1:-1|g|#mykey:myvalue",
				"statsdTestMetric2:365|g|#mykey:myvalue",
				"statsdTestMetric2:+300|g|#mykey:myvalue",
				"statsdTestMetric2:-200|g|#mykey:myvalue",
				"statsdTestMetric2:200|g|#mykey:myvalue",
			},
			expectedGauges: map[statsDMetricDescription]pmetric.ScopeMetrics{
				testDescription("statsdTestMetric1", "g",
					[]string{"mykey"}, []string{"myvalue"}): buildGaugeMetric(
					testStatsDMetric(
						"statsdTestMetric1",
						4101,
						false,
						"g",
						0,
						[]string{"mykey"},
						[]string{"myvalue"},
						0,
					), time.Unix(711, 0),
				),
				testDescription("statsdTestMetric2", "g",
					[]string{"mykey"}, []string{"myvalue"}): buildGaugeMetric(
					testStatsDMetric(
						"statsdTestMetric2",
						200,
						false,
						"g",
						0,
						[]string{"mykey"},
						[]string{"myvalue"},
						0,
					), time.Unix(711, 0),
				),
			},
			expectedCounters: map[statsDMetricDescription]pmetric.ScopeMetrics{},
		},
		{
			name: "counter with increment and sample rate",
			input: []string{
				"statsdTestMetric1:3000|c|#mykey:myvalue",
				"statsdTestMetric1:4000|c|#mykey:myvalue",
				"statsdTestMetric2:20|c|@0.8|#mykey:myvalue",
				"statsdTestMetric2:20|c|@0.8|#mykey:myvalue",
			},
			expectedGauges: map[statsDMetricDescription]pmetric.ScopeMetrics{},
			expectedCounters: map[statsDMetricDescription]pmetric.ScopeMetrics{
				testDescription("statsdTestMetric1", "c",
					[]string{"mykey"}, []string{"myvalue"}): buildCounterMetric(
					testStatsDMetric(
						"statsdTestMetric1",
						7000,
						false,
						"c",
						0,
						[]string{"mykey"},
						[]string{"myvalue"},
						0,
					), false, protocol.CounterTypeInt,
				),
				testDescription("statsdTestMetric2", "c",
					[]string{"mykey"}, []string{"myvalue"}): buildCounterMetric(
					testStatsDMetric(
						"statsdTestMetric2",
						50,
						false,
						"c",
						0,
						[]string{"mykey"},
						[]string{"myvalue"},
						0,
					), false, protocol.CounterTypeInt,
				),
			},
		},
		{
			name: "counter and gauge: one gauge and two counters",
			input: []string{
				"statsdTestMetric1:3000|c|#mykey:myvalue",
				"statsdTestMetric1:500|g|#mykey:myvalue",
				"statsdTestMetric1:400|g|#mykey:myvalue",
				"statsdTestMetric1:+20|g|#mykey:myvalue",
				"statsdTestMetric1:4000|c|#mykey:myvalue",
				"statsdTestMetric1:-1|g|#mykey:myvalue",
				"statsdTestMetric2:20|c|@0.8|#mykey:myvalue",
				"statsdTestMetric1:+2|g|#mykey:myvalue",
				"statsdTestMetric2:20|c|@0.8|#mykey:myvalue",
			},
			expectedGauges: map[statsDMetricDescription]pmetric.ScopeMetrics{
				testDescription("statsdTestMetric1", "g",
					[]string{"mykey"}, []string{"myvalue"}): buildGaugeMetric(
					testStatsDMetric(
						"statsdTestMetric1",
						421,
						false,
						"g",
						0,
						[]string{"mykey"},
						[]string{"myvalue"},
						0,
					), time.Unix(711, 0),
				),
			},
			expectedCounters: map[statsDMetricDescription]pmetric.ScopeMetrics{
				testDescription("statsdTestMetric1", "c",
					[]string{"mykey"}, []string{"myvalue"}): buildCounterMetric(
					testStatsDMetric(
						"statsdTestMetric1",
						7000,
						false,
						"c",
						0,
						[]string{"mykey"},
						[]string{"myvalue"},
						0,
					), false, protocol.CounterTypeInt,
				),
				testDescription("statsdTestMetric2", "c",
					[]string{"mykey"}, []string{"myvalue"}): buildCounterMetric(
					testStatsDMetric(
						"statsdTestMetric2",
						50,
						false,
						"c",
						0,
						[]string{"mykey"},
						[]string{"myvalue"},
						0,
					), false, protocol.CounterTypeInt,
				),
			},
		},
		{
			name: "counter and gauge: 2 gauges and 2 counters",
			input: []string{
				"statsdTestMetric1:500|g|#mykey:myvalue",
				"statsdTestMetric1:400|g|#mykey:myvalue1",
				"statsdTestMetric1:300|g|#mykey:myvalue",
				"statsdTestMetric1:-1|g|#mykey:myvalue1",
				"statsdTestMetric1:+20|g|#mykey:myvalue",
				"statsdTestMetric1:-1|g|#mykey:myvalue",
				"statsdTestMetric1:20|c|@0.1|#mykey:myvalue",
				"statsdTestMetric2:50|c|#mykey:myvalue",
				"statsdTestMetric1:15|c|#mykey:myvalue",
				"statsdTestMetric2:5|c|@0.2|#mykey:myvalue",
			},
			expectedGauges: map[statsDMetricDescription]pmetric.ScopeMetrics{
				testDescription("statsdTestMetric1", "g",
					[]string{"mykey"}, []string{"myvalue"}): buildGaugeMetric(
					testStatsDMetric(
						"statsdTestMetric1",
						319,
						false,
						"g",
						0,
						[]string{"mykey"},
						[]string{"myvalue"},
						0,
					), time.Unix(711, 0),
				),
				testDescription("statsdTestMetric1", "g",
					[]string{"mykey"}, []string{"myvalue1"}): buildGaugeMetric(
					testStatsDMetric(
						"statsdTestMetric1",
						399,
						false,
						"g",
						0,
						[]string{"mykey"},
						[]string{"myvalue1"},
						0,
					), time.Unix(711, 0),
				),
			},
			expectedCounters: map[statsDMetricDescription]pmetric.ScopeMetrics{
				testDescription("statsdTestMetric1", "c",
					[]string{"mykey"}, []string{"myvalue"}): buildCounterMetric(
					testStatsDMetric(
						"statsdTestMetric1",
						215,
						false,
						"c",
						0,
						[]string{"mykey"},
						[]string{"myvalue"},
						0,
					), false, protocol.CounterTypeInt,
				),
				testDescription("statsdTestMetric2", "c",
					[]string{"mykey"}, []string{"myvalue"}): buildCounterMetric(
					testStatsDMetric(
						"statsdTestMetric2",
						75,
						false,
						"c",
						0,
						[]string{"mykey"},
						[]string{"myvalue"},
						0,
					), false, protocol.CounterTypeInt,
				),
			},
		},
		{
			name: "counter and gauge: 2 timings and 2 histograms and 2 distribution",
			input: []string{
				"statsdTestMetric1:500|ms|#mykey:myvalue",
				"statsdTestMetric1:400|h|#mykey:myvalue",
				"statsdTestMetric1:300|ms|#mykey:myvalue",
				"statsdTestMetric1:10|h|@0.1|#mykey:myvalue",
				"statsdTestMetric1:100|d|#mykey:myvalue",
				"statsdTestMetric1:200|d|#mykey:myvalue",
			},
			expectedGauges:   map[statsDMetricDescription]pmetric.ScopeMetrics{},
			expectedCounters: map[statsDMetricDescription]pmetric.ScopeMetrics{},
			expectedTimer: []pmetric.ScopeMetrics{
				buildGaugeMetric(
					testStatsDMetric(
						"statsdTestMetric1",
						500,
						false,
						"ms",
						0,
						[]string{"mykey"},
						[]string{"myvalue"},
						0,
					), time.Unix(711, 0),
				),
				buildGaugeMetric(
					testStatsDMetric(
						"statsdTestMetric1",
						400,
						false,
						"h",
						0,
						[]string{"mykey"},
						[]string{"myvalue"},
						0,
					), time.Unix(711, 0),
				),
				buildGaugeMetric(
					testStatsDMetric(
						"statsdTestMetric1",
						300,
						false,
						"ms",
						0,
						[]string{"mykey"},
						[]string{"myvalue"},
						0,
					), time.Unix(711, 0),
				),
				buildGaugeMetric(
					testStatsDMetric(
						"statsdTestMetric1",
						10,
						false,
						"h",
						0,
						[]string{"mykey"},
						[]string{"myvalue"},
						0,
					), time.Unix(711, 0),
				),
				buildGaugeMetric(
					testStatsDMetric(
						"statsdTestMetric1",
						100,
						false,
						"d",
						0,
						[]string{"mykey"},
						[]string{"myvalue"},
						0,
					), time.Unix(711, 0),
				),
				buildGaugeMetric(
					testStatsDMetric(
						"statsdTestMetric1",
						200,
						false,
						"d",
						0,
						[]string{"mykey"},
						[]string{"myvalue"},
						0,
					), time.Unix(711, 0),
				),
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var err error
			p := &StatsDParser{}
			assert.NoError(t, p.Initialize(false, false, false, false, false, []protocol.TimerHistogramMapping{{StatsdType: "timer", ObserverType: "gauge"}, {StatsdType: "histogram", ObserverType: "gauge"}}, protocol.CounterTypeInt))
			p.lastIntervalTime = time.Unix(611, 0)
			addr, _ := net.ResolveUDPAddr("udp", "1.2.3.4:5678")
			addrKey := newNetAddr(addr)
			for _, line := range tt.input {
				err = p.Aggregate(line, addr)
			}
			if tt.err != nil {
				assert.Equal(t, tt.err, err)
			} else {
				assert.Equal(t, tt.expectedGauges, p.instrumentsByAddress[addrKey].gauges)
				assert.Equal(t, tt.expectedCounters, p.instrumentsByAddress[addrKey].counters)
				assert.Equal(t, tt.expectedTimer, p.instrumentsByAddress[addrKey].timersAndDistributions)
			}
		})
	}
}

func TestStatsDParser_AggregateByAddress(t *testing.T) {
	tests := []struct {
		name           string
		addresses      []net.Addr
		input          [][]string
		expectedGauges []map[statsDMetricDescription]pmetric.ScopeMetrics
	}{
		{
			name: "two addresses",
			addresses: []net.Addr{
				&net.UDPAddr{IP: []byte{1, 2, 3, 4}, Port: 5678},
				&net.UDPAddr{IP: []byte{255, 254, 253, 252}, Port: 251},
			},
			input: [][]string{
				{
					"statsdTestMetric1:1|g|#mykey:myvalue",
					"statsdTestMetric2:2|g|#mykey:myvalue",
					"statsdTestMetric1:+1|g|#mykey:myvalue",
					"statsdTestMetric1:+100|g|#mykey:myvalue",
					"statsdTestMetric1:+10000|g|#mykey:myvalue",
					"statsdTestMetric2:+5|g|#mykey:myvalue",
					"statsdTestMetric2:+500|g|#mykey:myvalue",
				}, {
					"statsdTestMetric1:1|g|#mykey:myvalue",
					"statsdTestMetric2:2|g|#mykey:myvalue",
					"statsdTestMetric1:+1|g|#mykey:myvalue",
					"statsdTestMetric1:+100|g|#mykey:myvalue",
					"statsdTestMetric1:+10000|g|#mykey:myvalue",
					"statsdTestMetric2:+5|g|#mykey:myvalue",
					"statsdTestMetric2:+500|g|#mykey:myvalue",
				},
			},
			expectedGauges: []map[statsDMetricDescription]pmetric.ScopeMetrics{
				{
					testDescription("statsdTestMetric1", "g",
						[]string{"mykey", "metric_type"}, []string{"myvalue", "gauge"}): buildGaugeMetric(
						testStatsDMetric(
							"statsdTestMetric1",
							10102,
							false,
							"g",
							0,
							[]string{"mykey", "metric_type"},
							[]string{"myvalue", "gauge"},
							0,
						), time.Unix(711, 0),
					),
					testDescription("statsdTestMetric2", "g",
						[]string{"mykey", "metric_type"}, []string{"myvalue", "gauge"}): buildGaugeMetric(
						testStatsDMetric(
							"statsdTestMetric2",
							507,
							false,
							"g",
							0,
							[]string{"mykey", "metric_type"},
							[]string{"myvalue", "gauge"},
							0,
						), time.Unix(711, 0),
					),
				},
				{
					testDescription("statsdTestMetric1", "g",
						[]string{"mykey", "metric_type"}, []string{"myvalue", "gauge"}): buildGaugeMetric(
						testStatsDMetric(
							"statsdTestMetric1",
							10102,
							false,
							"g",
							0,
							[]string{"mykey", "metric_type"},
							[]string{"myvalue", "gauge"},
							0,
						), time.Unix(711, 0),
					),
					testDescription("statsdTestMetric2", "g",
						[]string{"mykey", "metric_type"}, []string{"myvalue", "gauge"}): buildGaugeMetric(
						testStatsDMetric(
							"statsdTestMetric2",
							507,
							false,
							"g",
							0,
							[]string{"mykey", "metric_type"},
							[]string{"myvalue", "gauge"},
							0,
						), time.Unix(711, 0),
					),
				},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := &StatsDParser{}
			assert.NoError(t, p.Initialize(true, false, false, false, false, []protocol.TimerHistogramMapping{{StatsdType: "timer", ObserverType: "gauge"}, {StatsdType: "histogram", ObserverType: "gauge"}}, protocol.CounterTypeInt))
			p.lastIntervalTime = time.Unix(611, 0)
			for i, addr := range tt.addresses {
				for _, line := range tt.input[i] {
					assert.NoError(t, p.Aggregate(line, addr))
				}
			}
			for i, addr := range tt.addresses {
				addrKey := newNetAddr(addr)
				assert.Equal(t, tt.expectedGauges[i], p.instrumentsByAddress[addrKey].gauges)
			}
		})
	}
}

func TestStatsDParser_AggregateWithMetricType(t *testing.T) {
	timeNowFunc = func() time.Time {
		return time.Unix(711, 0)
	}

	tests := []struct {
		name             string
		input            []string
		expectedGauges   map[statsDMetricDescription]pmetric.ScopeMetrics
		expectedCounters map[statsDMetricDescription]pmetric.ScopeMetrics
		err              error
	}{
		{
			name: "gauge plus",
			input: []string{
				"statsdTestMetric1:1|g|#mykey:myvalue",
				"statsdTestMetric2:2|g|#mykey:myvalue",
				"statsdTestMetric1:+1|g|#mykey:myvalue",
				"statsdTestMetric1:+100|g|#mykey:myvalue",
				"statsdTestMetric1:+10000|g|#mykey:myvalue",
				"statsdTestMetric2:+5|g|#mykey:myvalue",
				"statsdTestMetric2:+500|g|#mykey:myvalue",
			},
			expectedGauges: map[statsDMetricDescription]pmetric.ScopeMetrics{
				testDescription("statsdTestMetric1", "g",
					[]string{"mykey", "metric_type"}, []string{"myvalue", "gauge"}): buildGaugeMetric(
					testStatsDMetric(
						"statsdTestMetric1",
						10102,
						false,
						"g",
						0,
						[]string{"mykey", "metric_type"},
						[]string{"myvalue", "gauge"},
						0,
					), time.Unix(711, 0),
				),
				testDescription("statsdTestMetric2", "g",
					[]string{"mykey", "metric_type"}, []string{"myvalue", "gauge"}): buildGaugeMetric(
					testStatsDMetric(
						"statsdTestMetric2",
						507,
						false,
						"g",
						0,
						[]string{"mykey", "metric_type"},
						[]string{"myvalue", "gauge"},
						0,
					), time.Unix(711, 0),
				),
			},
			expectedCounters: map[statsDMetricDescription]pmetric.ScopeMetrics{},
		},

		{
			name: "counter with increment and sample rate",
			input: []string{
				"statsdTestMetric1:3000|c|#mykey:myvalue",
				"statsdTestMetric1:4000|c|#mykey:myvalue",
				"statsdTestMetric2:20|c|@0.8|#mykey:myvalue",
				"statsdTestMetric2:20|c|@0.8|#mykey:myvalue",
			},
			expectedGauges: map[statsDMetricDescription]pmetric.ScopeMetrics{},
			expectedCounters: map[statsDMetricDescription]pmetric.ScopeMetrics{
				testDescription("statsdTestMetric1", "c",
					[]string{"mykey", "metric_type"}, []string{"myvalue", "counter"}): buildCounterMetric(
					testStatsDMetric(
						"statsdTestMetric1",
						7000,
						false,
						"c",
						0,
						[]string{"mykey", "metric_type"},
						[]string{"myvalue", "counter"},
						0,
					), false, protocol.CounterTypeInt,
				),
				testDescription("statsdTestMetric2", "c",
					[]string{"mykey", "metric_type"}, []string{"myvalue", "counter"}): buildCounterMetric(
					testStatsDMetric(
						"statsdTestMetric2",
						50,
						false,
						"c",
						0,
						[]string{"mykey", "metric_type"},
						[]string{"myvalue", "counter"},
						0,
					), false, protocol.CounterTypeInt,
				),
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var err error
			p := &StatsDParser{}
			assert.NoError(t, p.Initialize(true, false, false, false, false, []protocol.TimerHistogramMapping{{StatsdType: "timer", ObserverType: "gauge"}, {StatsdType: "histogram", ObserverType: "gauge"}}, protocol.CounterTypeInt))
			p.lastIntervalTime = time.Unix(611, 0)
			addr, _ := net.ResolveUDPAddr("udp", "1.2.3.4:5678")
			addrKey := newNetAddr(addr)
			for _, line := range tt.input {
				err = p.Aggregate(line, addr)
			}
			if tt.err != nil {
				assert.Equal(t, tt.err, err)
			} else {
				assert.Equal(t, tt.expectedGauges, p.instrumentsByAddress[addrKey].gauges)
				assert.Equal(t, tt.expectedCounters, p.instrumentsByAddress[addrKey].counters)
			}
		})
	}
}

func TestStatsDParser_AggregateWithIsMonotonicCounter(t *testing.T) {
	timeNowFunc = func() time.Time {
		return time.Unix(711, 0)
	}

	tests := []struct {
		name             string
		input            []string
		expectedGauges   map[statsDMetricDescription]pmetric.ScopeMetrics
		expectedCounters map[statsDMetricDescription]pmetric.ScopeMetrics
		err              error
	}{
		{
			name: "counter with increment and sample rate",
			input: []string{
				"statsdTestMetric1:3000|c|#mykey:myvalue",
				"statsdTestMetric1:4000|c|#mykey:myvalue",
				"statsdTestMetric2:20|c|@0.8|#mykey:myvalue",
				"statsdTestMetric2:20|c|@0.8|#mykey:myvalue",
			},
			expectedGauges: map[statsDMetricDescription]pmetric.ScopeMetrics{},
			expectedCounters: map[statsDMetricDescription]pmetric.ScopeMetrics{
				testDescription("statsdTestMetric1", "c",
					[]string{"mykey"}, []string{"myvalue"}): buildCounterMetric(
					testStatsDMetric(
						"statsdTestMetric1",
						7000,
						false,
						"c",
						0,
						[]string{"mykey"},
						[]string{"myvalue"},
						0,
					), true, protocol.CounterTypeInt,
				),
				testDescription("statsdTestMetric2", "c",
					[]string{"mykey"}, []string{"myvalue"}): buildCounterMetric(
					testStatsDMetric(
						"statsdTestMetric2",
						50,
						false,
						"c",
						0,
						[]string{"mykey"},
						[]string{"myvalue"},
						0,
					), true, protocol.CounterTypeInt,
				),
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var err error
			p := &StatsDParser{}
			assert.NoError(t, p.Initialize(false, false, true, false, false, []protocol.TimerHistogramMapping{{StatsdType: "timer", ObserverType: "gauge"}, {StatsdType: "histogram", ObserverType: "gauge"}}, protocol.CounterTypeInt))
			p.lastIntervalTime = time.Unix(611, 0)
			addr, _ := net.ResolveUDPAddr("udp", "1.2.3.4:5678")
			addrKey := newNetAddr(addr)
			for _, line := range tt.input {
				err = p.Aggregate(line, addr)
			}
			if tt.err != nil {
				assert.Equal(t, tt.err, err)
			} else {
				assert.Equal(t, tt.expectedGauges, p.instrumentsByAddress[addrKey].gauges)
				assert.Equal(t, tt.expectedCounters, p.instrumentsByAddress[addrKey].counters)
			}
		})
	}
}

func TestStatsDParser_AggregateWithCounterTypeFloat(t *testing.T) {
	timeNowFunc = func() time.Time {
		return time.Unix(711, 0)
	}

	p := &StatsDParser{}
	assert.NoError(t, p.Initialize(false, false, false, false, false, []protocol.TimerHistogramMapping{{StatsdType: "timer", ObserverType: "gauge"}, {StatsdType: "histogram", ObserverType: "gauge"}}, protocol.CounterTypeFloat))
	p.lastIntervalTime = time.Unix(611, 0)
	addr, _ := net.ResolveUDPAddr("udp", "1.2.3.4:5678")
	addrKey := newNetAddr(addr)

	// Two counters with sample rate 0.8: each 20/0.8 = 25.0, aggregated = 50.0
	assert.NoError(t, p.Aggregate("statsdTestMetric1:20|c|@0.8|#mykey:myvalue", addr))
	assert.NoError(t, p.Aggregate("statsdTestMetric1:20|c|@0.8|#mykey:myvalue", addr))

	// Counter without sample rate: 3000 + 4000 = 7000.0
	assert.NoError(t, p.Aggregate("statsdTestMetric2:3000|c|#mykey:myvalue", addr))
	assert.NoError(t, p.Aggregate("statsdTestMetric2:4000|c|#mykey:myvalue", addr))

	counters := p.instrumentsByAddress[addrKey].counters

	desc1 := testDescription("statsdTestMetric1", "c", []string{"mykey"}, []string{"myvalue"})
	dp1 := counters[desc1].Metrics().At(0).Sum().DataPoints().At(0)
	assert.Equal(t, 50.0, dp1.DoubleValue())

	desc2 := testDescription("statsdTestMetric2", "c", []string{"mykey"}, []string{"myvalue"})
	dp2 := counters[desc2].Metrics().At(0).Sum().DataPoints().At(0)
	assert.Equal(t, 7000.0, dp2.DoubleValue())
}

func TestStatsDParser_AggregateWithCounterTypeStochasticInt(t *testing.T) {
	timeNowFunc = func() time.Time {
		return time.Unix(711, 0)
	}

	p := &StatsDParser{}
	assert.NoError(t, p.Initialize(false, false, false, false, false, []protocol.TimerHistogramMapping{{StatsdType: "timer", ObserverType: "gauge"}, {StatsdType: "histogram", ObserverType: "gauge"}}, protocol.CounterTypeStochasticInt))
	p.lastIntervalTime = time.Unix(611, 0)
	addr, _ := net.ResolveUDPAddr("udp", "1.2.3.4:5678")
	addrKey := newNetAddr(addr)

	// Whole number values without sample rate: stochasticRound is deterministic for integers
	assert.NoError(t, p.Aggregate("statsdTestMetric1:3000|c|#mykey:myvalue", addr))
	assert.NoError(t, p.Aggregate("statsdTestMetric1:4000|c|#mykey:myvalue", addr))

	counters := p.instrumentsByAddress[addrKey].counters
	desc := testDescription("statsdTestMetric1", "c", []string{"mykey"}, []string{"myvalue"})
	dp := counters[desc].Metrics().At(0).Sum().DataPoints().At(0)
	assert.Equal(t, int64(7000), dp.IntValue())
}

func TestStatsDParser_AggregateTimerWithSummary(t *testing.T) {
	timeNowFunc = func() time.Time {
		return time.Unix(711, 0)
	}

	tests := []struct {
		name              string
		input             []string
		expectedSummaries map[statsDMetricDescription]summaryMetric
		err               error
	}{
		{
			name: "timer",
			input: []string{
				"statsdTestMetric1:1|ms|#mykey:myvalue",
				"statsdTestMetric2:2|ms|#mykey:myvalue",
				"statsdTestMetric1:1|ms|#mykey:myvalue",
				"statsdTestMetric1:10|ms|#mykey:myvalue",
				"statsdTestMetric1:20|ms|#mykey:myvalue",
				"statsdTestMetric2:5|ms|#mykey:myvalue",
				"statsdTestMetric2:10|ms|#mykey:myvalue",
				"statsdTestMetric1:20|ms|#mykey:myvalue",
			},
			expectedSummaries: map[statsDMetricDescription]summaryMetric{
				testDescription("statsdTestMetric1", "ms",
					[]string{"mykey"}, []string{"myvalue"}): {
					points:  []float64{1, 1, 10, 20, 20},
					weights: []float64{1, 1, 1, 1, 1},
				},
				testDescription("statsdTestMetric2", "ms",
					[]string{"mykey"}, []string{"myvalue"}): {
					points:  []float64{2, 5, 10},
					weights: []float64{1, 1, 1},
				},
			},
		},
		{
			name: "histogram",
			input: []string{
				"statsdTestMetric1:1|h|#mykey:myvalue",
				"statsdTestMetric2:2|h|#mykey:myvalue",
				"statsdTestMetric1:1|h|#mykey:myvalue",
				"statsdTestMetric1:10|h|#mykey:myvalue",
				"statsdTestMetric1:20|h|#mykey:myvalue",
				"statsdTestMetric2:5|h|#mykey:myvalue",
				"statsdTestMetric2:10|h|#mykey:myvalue",
			},
			expectedSummaries: map[statsDMetricDescription]summaryMetric{
				testDescription("statsdTestMetric1", "h",
					[]string{"mykey"}, []string{"myvalue"}): {
					points:      []float64{1, 1, 10, 20},
					weights:     []float64{1, 1, 1, 1},
					percentiles: []float64{0, 95, 99},
				},
				testDescription("statsdTestMetric2", "h",
					[]string{"mykey"}, []string{"myvalue"}): {
					points:      []float64{2, 5, 10},
					weights:     []float64{1, 1, 1},
					percentiles: []float64{0, 95, 99},
				},
			},
		},
		{
			name: "histogram_sampled",
			input: []string{
				"statsdTestMetric1:300|h|@0.1|#mykey:myvalue",
				"statsdTestMetric1:100|h|@0.05|#mykey:myvalue",
				"statsdTestMetric1:300|h|@0.1|#mykey:myvalue",
				"statsdTestMetric1:200|h|@0.01|#mykey:myvalue",
			},
			expectedSummaries: map[statsDMetricDescription]summaryMetric{
				testDescription("statsdTestMetric1", "h",
					[]string{"mykey"}, []string{"myvalue"}): {
					points:      []float64{300, 100, 300, 200},
					weights:     []float64{10, 20, 10, 100},
					percentiles: []float64{0, 95, 99},
				},
			},
		},
		{
			name: "distribution",
			input: []string{
				"statsdTestMetric1:1|d|#mykey:myvalue",
				"statsdTestMetric2:2|d|#mykey:myvalue",
				"statsdTestMetric1:1|d|#mykey:myvalue",
				"statsdTestMetric1:10|d|#mykey:myvalue",
				"statsdTestMetric1:20|d|#mykey:myvalue",
				"statsdTestMetric2:5|d|#mykey:myvalue",
				"statsdTestMetric2:10|d|#mykey:myvalue",
			},
			expectedSummaries: map[statsDMetricDescription]summaryMetric{
				testDescription("statsdTestMetric1", "d",
					[]string{"mykey"}, []string{"myvalue"}): {
					points:      []float64{1, 1, 10, 20},
					weights:     []float64{1, 1, 1, 1},
					percentiles: []float64{0, 95, 99},
				},
				testDescription("statsdTestMetric2", "d",
					[]string{"mykey"}, []string{"myvalue"}): {
					points:      []float64{2, 5, 10},
					weights:     []float64{1, 1, 1},
					percentiles: []float64{0, 95, 99},
				},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var err error
			p := &StatsDParser{}

			assert.NoError(t, p.Initialize(false, false, false, false, false, []protocol.TimerHistogramMapping{{StatsdType: "timer", ObserverType: "summary"}, {StatsdType: "histogram", ObserverType: "summary", Summary: protocol.SummaryConfig{Percentiles: []float64{0, 95, 99}}}}, protocol.CounterTypeInt))
			addr, _ := net.ResolveUDPAddr("udp", "1.2.3.4:5678")
			addrKey := newNetAddr(addr)
			for _, line := range tt.input {
				err = p.Aggregate(line, addr)
			}
			if tt.err != nil {
				assert.Equal(t, tt.err, err)
			} else {
				assert.Equal(t, tt.expectedSummaries, p.instrumentsByAddress[addrKey].summaries)
			}
		})
	}
}

func TestStatsDParser_Initialize(t *testing.T) {
	p := &StatsDParser{}
	assert.NoError(t, p.Initialize(true, false, false, false, false, []protocol.TimerHistogramMapping{{StatsdType: "timer", ObserverType: "gauge"}, {StatsdType: "histogram", ObserverType: "gauge"}}, protocol.CounterTypeInt))
	teststatsdDMetricdescription := statsDMetricDescription{
		name:       "test",
		metricType: "g",
		attrs:      *attribute.EmptySet(),
	}
	addr, _ := net.ResolveUDPAddr("udp", "1.2.3.4:5678")
	addrKey := newNetAddr(addr)
	instrument := newInstruments(addr)
	instrument.gauges[teststatsdDMetricdescription] = pmetric.ScopeMetrics{}
	p.instrumentsByAddress[addrKey] = instrument
	assert.Len(t, p.instrumentsByAddress, 1)
	assert.Len(t, p.instrumentsByAddress[addrKey].gauges, 1)
	assert.Equal(t, protocol.GaugeObserver, p.timerEvents.method)
	assert.Equal(t, protocol.GaugeObserver, p.histogramEvents.method)
}

func TestStatsDParser_GetMetricsWithMetricType(t *testing.T) {
	p := &StatsDParser{}
	assert.NoError(t, p.Initialize(true, false, false, false, false, []protocol.TimerHistogramMapping{{StatsdType: "timer", ObserverType: "gauge"}, {StatsdType: "histogram", ObserverType: "gauge"}}, protocol.CounterTypeInt))
	instrument := newInstruments(nil)
	instrument.gauges[testDescription("statsdTestMetric1", "g",
		[]string{"mykey", "metric_type"}, []string{"myvalue", "gauge"})] = buildGaugeMetric(
		testStatsDMetric(
			"testGauge1",
			1,
			false,
			"g",
			0,
			[]string{"mykey", "metric_type"},
			[]string{"myvalue", "gauge"},
			0,
		), time.Unix(711, 0),
	)
	instrument.gauges[testDescription("statsdTestMetric1", "g",
		[]string{"mykey2", "metric_type"}, []string{"myvalue2", "gauge"})] = buildGaugeMetric(
		testStatsDMetric(
			"statsdTestMetric1",
			10102,
			false,
			"g",
			0,
			[]string{"mykey2", "metric_type"},
			[]string{"myvalue2", "gauge"},
			0,
		), time.Unix(711, 0),
	)
	instrument.counters[testDescription("statsdTestMetric1", "g",
		[]string{"mykey", "metric_type"}, []string{"myvalue", "gauge"})] = buildCounterMetric(
		testStatsDMetric(
			"statsdTestMetric1",
			10102,
			false,
			"g",
			0,
			[]string{"mykey", "metric_type"},
			[]string{"myvalue", "gauge"},
			0,
		), false, protocol.CounterTypeInt,
	)
	instrument.timersAndDistributions = append(instrument.timersAndDistributions, buildGaugeMetric(
		testStatsDMetric(
			"statsdTestMetric1",
			10102,
			false,
			"ms",
			0,
			[]string{"mykey2", "metric_type"},
			[]string{"myvalue2", "gauge"},
			0,
		), time.Unix(711, 0),
	))
	instrument.summaries = map[statsDMetricDescription]summaryMetric{
		testDescription("statsdTestMetric1", "h",
			[]string{"mykey"}, []string{"myvalue"}): {
			points:  []float64{1, 1, 10, 20},
			weights: []float64{1, 1, 1, 1},
		},
	}
	p.instrumentsByAddress[netAddr{}] = instrument
	metrics := p.GetMetrics()[0].Metrics
	assert.Equal(t, 5, metrics.ResourceMetrics().At(0).ScopeMetrics().Len())
}

func TestStatsDParser_Mappings(t *testing.T) {
	type testCase struct {
		name    string
		mapping []protocol.TimerHistogramMapping
		expect  map[string]string
	}

	for _, tc := range []testCase{
		{
			name: "timer-gauge-histo-summary",
			mapping: []protocol.TimerHistogramMapping{
				{StatsdType: "timer", ObserverType: "gauge"},
				{StatsdType: "histogram", ObserverType: "summary"},
			},
			expect: map[string]string{
				"Summary": "H",
				"Gauge":   "T",
			},
		},
		{
			name: "histo-to-summary",
			mapping: []protocol.TimerHistogramMapping{
				{StatsdType: "histogram", ObserverType: "summary"},
			},
			expect: map[string]string{
				"Summary": "H",
			},
		},
		{
			name: "timer-summary-histo-gauge",
			mapping: []protocol.TimerHistogramMapping{
				{StatsdType: "timer", ObserverType: "summary"},
				{StatsdType: "histogram", ObserverType: "gauge"},
			},
			expect: map[string]string{
				"Summary": "T",
				"Gauge":   "H",
			},
		},
		{
			name: "timer-to-gauge",
			mapping: []protocol.TimerHistogramMapping{
				{StatsdType: "timer", ObserverType: "gauge"},
			},
			expect: map[string]string{
				"Gauge": "T",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &StatsDParser{}

			assert.NoError(t, p.Initialize(false, false, false, false, false, tc.mapping, protocol.CounterTypeInt))

			addr, _ := net.ResolveUDPAddr("udp", "1.2.3.4:5678")
			assert.NoError(t, p.Aggregate("H:10|h", addr))
			assert.NoError(t, p.Aggregate("T:10|ms", addr))

			typeNames := map[string]string{}

			metrics := p.GetMetrics()[0].Metrics
			ilm := metrics.ResourceMetrics().At(0).ScopeMetrics()
			for i := 0; i < ilm.Len(); i++ {
				ilms := ilm.At(i).Metrics()
				for j := 0; j < ilms.Len(); j++ {
					m := ilms.At(j)
					typeNames[m.Type().String()] = m.Name()
				}
			}

			assert.Equal(t, tc.expect, typeNames)
		})
	}
}

func TestStatsDParser_ScopeIsIncluded(t *testing.T) {
	const devVersion = "dev-0.0.1"

	p := &StatsDParser{
		BuildInfo: component.BuildInfo{
			Version: devVersion,
		},
	}
	testAddress, _ := net.ResolveUDPAddr("udp", "1.2.3.4:5678")

	err := p.Initialize(true, false, false, false, false,
		[]protocol.TimerHistogramMapping{
			{StatsdType: "timer", ObserverType: "summary"},
			{StatsdType: "histogram", ObserverType: "histogram"},
		},
		protocol.CounterTypeInt,
	)
	require.NoError(t, err)
	require.NoError(t, p.Aggregate("test.metric:1|c", testAddress))
	require.NoError(t, p.Aggregate("test.metric:2|g", testAddress))
	require.NoError(t, p.Aggregate("test.metric:42|h", testAddress))
	require.NoError(t, p.Aggregate("statsdTestMetric1:1|ms|#mykey:myvalue", testAddress))
	require.NoError(t, p.Aggregate("test.metric:-42|ms", testAddress))

	metrics := p.GetMetrics()[0].Metrics

	require.Equal(t, 1, metrics.ResourceMetrics().Len())
	require.Equal(t, 5, metrics.MetricCount())

	el := metrics.ResourceMetrics().At(0)
	for i := 0; i < metrics.MetricCount(); i++ {
		scope := el.ScopeMetrics().At(i).Scope()

		assert.Equal(t, receiverName, scope.Name())
		assert.Equal(t, devVersion, scope.Version())
	}
}

func TestTimeNowFunc(t *testing.T) {
	timeNow := timeNowFunc()
	assert.NotNil(t, timeNow)
}

func TestStatsDParser_AggregateTimerWithHistogram(t *testing.T) {
	timeNowFunc = func() time.Time {
		return time.Unix(711, 0)
	}
	// It is easiest to validate data in tests such as this by limiting the
	// histogram size to a small number and then setting the maximum range
	// to test at scale 0, which is easy to reason about.  The tests use
	// max size 10, so tests w/ a range of 2**10 appear below.
	normalMapping := []protocol.TimerHistogramMapping{
		{
			StatsdType:   "timer",
			ObserverType: "histogram",
			Histogram: protocol.HistogramConfig{
				MaxSize: 10,
				ExplicitBuckets: []protocol.ExplicitBucket{
					{
						MatcherPattern: "nomatch",
						Buckets:        []float64{1, 2, 3},
					},
				},
			},
		},
		{
			StatsdType:   "histogram",
			ObserverType: "histogram",
			Histogram: protocol.HistogramConfig{
				MaxSize: 10,
				ExplicitBuckets: []protocol.ExplicitBucket{
					{
						MatcherPattern: "nomatch",
						Buckets:        []float64{1, 2, 3},
					},
				},
			},
		},
	}

	newPoint := func() (pmetric.Metrics, pmetric.ExponentialHistogramDataPoint) {
		data := pmetric.NewMetrics()
		ilm := data.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty()
		m := ilm.Metrics().AppendEmpty()
		m.SetName("expohisto")
		ep := m.SetEmptyExponentialHistogram()
		ep.SetAggregationTemporality(pmetric.AggregationTemporalityDelta)
		dp := ep.DataPoints().AppendEmpty()

		dp.Attributes().PutStr("mykey", "myvalue")
		return data, dp
	}

	tests := []struct {
		name     string
		input    []string
		expected pmetric.Metrics
		mapping  []protocol.TimerHistogramMapping
	}{
		{
			name: "basic",
			input: []string{
				"expohisto:0|ms|#mykey:myvalue",
				"expohisto:1.5|ms|#mykey:myvalue",
				"expohisto:2.5|ms|#mykey:myvalue",
				"expohisto:4.5|ms|#mykey:myvalue",
				"expohisto:8.5|ms|#mykey:myvalue",
				"expohisto:16.5|ms|#mykey:myvalue",
				"expohisto:32.5|ms|#mykey:myvalue",
				"expohisto:64.5|ms|#mykey:myvalue",
				"expohisto:128.5|ms|#mykey:myvalue",
				"expohisto:256.5|ms|#mykey:myvalue",
				"expohisto:512.5|ms|#mykey:myvalue",
			},
			expected: func() pmetric.Metrics {
				data, dp := newPoint()
				dp.SetCount(11)
				dp.SetSum(1028)
				dp.SetMin(0)
				dp.SetMax(512.5)
				dp.SetZeroCount(1)
				dp.SetScale(0)
				dp.Positive().SetOffset(0)
				dp.Positive().BucketCounts().FromRaw([]uint64{
					1, 1, 1, 1, 1, 1, 1, 1, 1, 1,
				})
				return data
			}(),
			mapping: normalMapping,
		},
		{
			name: "negative",
			input: []string{
				"expohisto:-0|ms|#mykey:myvalue",
				"expohisto:-1.5|ms|#mykey:myvalue",
				"expohisto:-2.5|ms|#mykey:myvalue",
				"expohisto:-4.5|ms|#mykey:myvalue",
				"expohisto:-8.5|ms|#mykey:myvalue",
				"expohisto:-16.5|ms|#mykey:myvalue",
				"expohisto:-32.5|ms|#mykey:myvalue",
				"expohisto:-64.5|ms|#mykey:myvalue",
				"expohisto:-128.5|ms|#mykey:myvalue",
				"expohisto:-256.5|ms|#mykey:myvalue",
				"expohisto:-512.5|ms|#mykey:myvalue",
			},
			expected: func() pmetric.Metrics {
				data, dp := newPoint()
				dp.SetCount(11)
				dp.SetSum(-1028)
				dp.SetMin(-512.5)
				dp.SetMax(0)
				dp.SetZeroCount(1)
				dp.SetScale(0)
				dp.Negative().SetOffset(0)
				dp.Negative().BucketCounts().FromRaw([]uint64{
					1, 1, 1, 1, 1, 1, 1, 1, 1, 1,
				})
				return data
			}(),
			mapping: normalMapping,
		},
		{
			name: "halffull",
			input: []string{
				"expohisto:1.5|ms|#mykey:myvalue",
				"expohisto:4.5|ms|#mykey:myvalue",
				"expohisto:16.5|ms|#mykey:myvalue",
				"expohisto:64.5|ms|#mykey:myvalue",
				"expohisto:512.5|ms|#mykey:myvalue",
			},
			expected: func() pmetric.Metrics {
				data, dp := newPoint()
				dp.SetCount(5)
				dp.SetSum(599.5)
				dp.SetMin(1.5)
				dp.SetMax(512.5)
				dp.SetZeroCount(0)
				dp.SetScale(0)
				dp.Positive().SetOffset(0)
				dp.Positive().BucketCounts().FromRaw([]uint64{
					1, 0, 1, 0, 1, 0, 1, 0, 0, 1,
				})
				return data
			}(),
			mapping: normalMapping,
		},
		{
			name: "one_each",
			input: []string{
				"expohisto:1|h|#mykey:myvalue",
				"expohisto:0|h|#mykey:myvalue",
				"expohisto:-1|h|#mykey:myvalue",
			},
			expected: func() pmetric.Metrics {
				data, dp := newPoint()
				dp.SetCount(3)
				dp.SetSum(0)
				dp.SetMin(-1)
				dp.SetMax(1)
				dp.SetZeroCount(1)
				dp.SetScale(logarithm.MaxScale)
				dp.Positive().SetOffset(-1)
				dp.Negative().SetOffset(-1)
				dp.Positive().BucketCounts().FromRaw([]uint64{
					1,
				})
				dp.Negative().BucketCounts().FromRaw([]uint64{
					1,
				})
				return data
			}(),
			mapping: normalMapping,
		},
		{
			name: "all_zeros",
			input: []string{
				"expohisto:0|h|#mykey:myvalue",
				"expohisto:0|h|#mykey:myvalue",
				"expohisto:0|h|#mykey:myvalue",
				"expohisto:0|h|#mykey:myvalue",
			},
			expected: func() pmetric.Metrics {
				data, dp := newPoint()
				dp.SetCount(4)
				dp.SetSum(0)
				dp.SetMin(0)
				dp.SetMax(0)
				dp.SetZeroCount(4)
				dp.SetScale(logarithm.MaxScale)
				return data
			}(),
			mapping: normalMapping,
		},
		{
			name: "sampled",
			input: []string{
				"expohisto:1|h|@0.125|#mykey:myvalue",
				"expohisto:0|h|@0.25|#mykey:myvalue",
				"expohisto:-1|h|@0.5|#mykey:myvalue",
			},
			expected: func() pmetric.Metrics {
				data, dp := newPoint()
				dp.SetCount(14)
				dp.SetSum(6)
				dp.SetMin(-1)
				dp.SetMax(1)
				dp.SetZeroCount(4)
				dp.SetScale(logarithm.MaxScale)
				dp.Positive().SetOffset(-1)
				dp.Negative().SetOffset(-1)
				dp.Positive().BucketCounts().FromRaw([]uint64{
					8, // 1 / 0.125
				})
				dp.Negative().BucketCounts().FromRaw([]uint64{
					2, // 1 / 0.5
				})
				return data
			}(),
			mapping: normalMapping,
		},
		{
			name: "one_each_distribution",
			input: []string{
				"expohisto:1|d|#mykey:myvalue",
				"expohisto:0|d|#mykey:myvalue",
				"expohisto:-1|d|#mykey:myvalue",
			},
			expected: func() pmetric.Metrics {
				data, dp := newPoint()
				dp.SetCount(3)
				dp.SetSum(0)
				dp.SetMin(-1)
				dp.SetMax(1)
				dp.SetZeroCount(1)
				dp.SetScale(logarithm.MaxScale)
				dp.Positive().SetOffset(-1)
				dp.Negative().SetOffset(-1)
				dp.Positive().BucketCounts().FromRaw([]uint64{
					1,
				})
				dp.Negative().BucketCounts().FromRaw([]uint64{
					1,
				})
				return data
			}(),
			mapping: normalMapping,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var err error
			p := &StatsDParser{}
			assert.NoError(t, p.Initialize(false, false, false, false, false, tt.mapping, protocol.CounterTypeInt))
			addr, _ := net.ResolveUDPAddr("udp", "1.2.3.4:5678")
			for _, line := range tt.input {
				err = p.Aggregate(line, addr)
				assert.NoError(t, err)
			}
			var nodiffs []*metricstestutil.MetricDiff
			assert.Equal(t, nodiffs, metricstestutil.DiffMetrics(nodiffs, tt.expected, p.GetMetrics()[0].Metrics))
		})
	}
}

func TestStatsDParser_HistogramExplicitBucket(t *testing.T) {
	timeNowFunc = func() time.Time {
		return time.Unix(711, 0)
	}
	newPoint := func(name string) (pmetric.Metrics, pmetric.HistogramDataPoint) {
		data := pmetric.NewMetrics()
		ilm := data.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty()
		m := ilm.Metrics().AppendEmpty()
		m.SetName(name)
		ep := m.SetEmptyHistogram()
		ep.SetAggregationTemporality(pmetric.AggregationTemporalityDelta)
		dp := ep.DataPoints().AppendEmpty()

		return data, dp
	}
	tt := []struct {
		Name           string
		Input          []string
		ExpectedOutput pmetric.Metrics
	}{
		{
			Name: "foo matched pattern",
			Input: []string{
				"foo:0.1|h",
				"foo:0.3|h",
				"foo:0.6|h",
			},
			ExpectedOutput: func() pmetric.Metrics {
				data, dp := newPoint("foo")
				dp.SetCount(3)
				dp.SetSum(1)
				dp.SetMin(.1)
				dp.SetMax(.6)
				dp.BucketCounts().FromRaw([]uint64{1, 1, 1, 0})
				dp.ExplicitBounds().FromRaw([]float64{.1, .5, 1})

				return data
			}(),
		},
		{
			Name: "foo.bar matched first pattern",
			Input: []string{
				"foo.bar:0.1|h",
				"foo.bar:0.3|h",
			},
			ExpectedOutput: func() pmetric.Metrics {
				data, dp := newPoint("foo.bar")
				dp.SetCount(2)
				dp.SetSum(.4)
				dp.SetMin(.1)
				dp.SetMax(.3)
				dp.BucketCounts().FromRaw([]uint64{1, 1, 0, 0})
				dp.ExplicitBounds().FromRaw([]float64{.1, .5, 1})
				return data
			}(),
		},
		{
			Name: "foo.bar matched first pattern Inf bucket",
			Input: []string{
				"foo.bar:0.1|h",
				"foo.bar:0.3|h",
				"foo.bar:3|h",
			},
			ExpectedOutput: func() pmetric.Metrics {
				data, dp := newPoint("foo.bar")
				dp.SetCount(3)
				dp.SetSum(3.4)
				dp.SetMin(.1)
				dp.SetMax(3)
				dp.BucketCounts().FromRaw([]uint64{1, 1, 0, 1})
				dp.ExplicitBounds().FromRaw([]float64{.1, .5, 1})
				return data
			}(),
		},
		{
			Name: "fox.bar.baz matched second pattern Inf bucket",
			Input: []string{
				"fox.bar.baz:1|h",
				"fox.bar.baz:3|h",
				"fox.bar.baz:30|h",
			},
			ExpectedOutput: func() pmetric.Metrics {
				data, dp := newPoint("fox.bar.baz")
				dp.SetCount(3)
				dp.SetSum(34)
				dp.SetMin(1)
				dp.SetMax(30)
				dp.BucketCounts().FromRaw([]uint64{1, 1, 0, 1})
				dp.ExplicitBounds().FromRaw([]float64{1, 5, 10})
				return data
			}(),
		},
		{
			// copied from TestStatsDParser_AggregateTimerWithHistogram/one_each_distribution
			Name: "no match pattern for explicit bucket",
			Input: []string{
				"expohisto:1|d|#mykey:myvalue",
				"expohisto:0|d|#mykey:myvalue",
				"expohisto:-1|d|#mykey:myvalue",
			},
			ExpectedOutput: func() pmetric.Metrics {
				data := pmetric.NewMetrics()
				ilm := data.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty()
				m := ilm.Metrics().AppendEmpty()
				m.SetName("expohisto")
				ep := m.SetEmptyExponentialHistogram()
				ep.SetAggregationTemporality(pmetric.AggregationTemporalityDelta)
				dp := ep.DataPoints().AppendEmpty()
				dp.Attributes().PutStr("mykey", "myvalue")

				dp.SetCount(3)
				dp.SetSum(0)
				dp.SetMin(-1)
				dp.SetMax(1)
				dp.SetZeroCount(1)
				dp.SetScale(logarithm.MaxScale)
				dp.Positive().SetOffset(-1)
				dp.Negative().SetOffset(-1)
				dp.Positive().BucketCounts().FromRaw([]uint64{
					1,
				})
				dp.Negative().BucketCounts().FromRaw([]uint64{
					1,
				})
				return data
			}(),
		},
	}
	addr, _ := net.ResolveUDPAddr("udp", "1.2.3.4:5678")

	for i := range tt {
		tc := tt[i]
		t.Run(tc.Name, func(t *testing.T) {
			r := require.New(t)
			p := &StatsDParser{}
			r.NoError(p.Initialize(false, false, false, false, false, []protocol.TimerHistogramMapping{
				{
					StatsdType:   "histogram",
					ObserverType: "histogram",
					Histogram: protocol.HistogramConfig{
						ExplicitBuckets: []protocol.ExplicitBucket{
							{
								MatcherPattern: "foo.*",
								Buckets:        []float64{0.1, 0.5, 1},
							},
							{
								MatcherPattern: "fox.bar.*",
								Buckets:        []float64{1, 5, 10},
							},
						},
						MaxSize: 10,
					},
				},
			}, protocol.CounterTypeInt))

			for j := range tc.Input {
				r.NoError(p.Aggregate(tc.Input[j], addr))
			}
			var nodiffs []*metricstestutil.MetricDiff
			assert.Equal(t, nodiffs, metricstestutil.DiffMetrics(nodiffs, tc.ExpectedOutput, p.GetMetrics()[0].Metrics))
		})
	}
}

func TestStatsDParser_TimingExplicitBucket(t *testing.T) {
	originalTimeNowFunc := timeNowFunc
	timeNowFunc = func() time.Time {
		return time.Unix(711, 0)
	}
	t.Cleanup(func() {
		timeNowFunc = originalTimeNowFunc
	})

	expected := pmetric.NewMetrics()
	ilm := expected.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty()
	m := ilm.Metrics().AppendEmpty()
	m.SetName("timer.duration")
	histogram := m.SetEmptyHistogram()
	histogram.SetAggregationTemporality(pmetric.AggregationTemporalityDelta)
	dp := histogram.DataPoints().AppendEmpty()
	dp.SetCount(4)
	dp.SetSum(555.5)
	dp.SetMin(0.5)
	dp.SetMax(500)
	dp.BucketCounts().FromRaw([]uint64{1, 1, 1, 1})
	dp.ExplicitBounds().FromRaw([]float64{1, 10, 100})

	p := &StatsDParser{}
	require.NoError(t, p.Initialize(false, false, false, false, false, []protocol.TimerHistogramMapping{
		{
			StatsdType:   "timing",
			ObserverType: "histogram",
			Histogram: protocol.HistogramConfig{
				ExplicitBuckets: []protocol.ExplicitBucket{
					{
						MatcherPattern: "timer.*",
						Buckets:        []float64{1, 10, 100},
					},
				},
				MaxSize: 10,
			},
		},
	}, protocol.CounterTypeInt))

	addr, _ := net.ResolveUDPAddr("udp", "1.2.3.4:5678")
	for _, input := range []string{
		"timer.duration:0.5|ms",
		"timer.duration:5|ms",
		"timer.duration:50|ms",
		"timer.duration:500|ms",
	} {
		require.NoError(t, p.Aggregate(input, addr))
	}

	var nodiffs []*metricstestutil.MetricDiff
	assert.Equal(t, nodiffs, metricstestutil.DiffMetrics(nodiffs, expected, p.GetMetrics()[0].Metrics))
}

func TestStatsDParser_IPOnlyAggregation(t *testing.T) {
	const devVersion = "dev-0.0.1"
	p := &StatsDParser{
		BuildInfo: component.BuildInfo{
			Version: devVersion,
		},
	}
	testAddr01, _ := net.ResolveUDPAddr("udp", "1.2.3.4:5678")
	testAddr02, _ := net.ResolveUDPAddr("udp", "1.2.3.4:8765")

	err := p.Initialize(true, false, false, true, false,
		[]protocol.TimerHistogramMapping{
			{StatsdType: "timer", ObserverType: "summary"},
			{StatsdType: "histogram", ObserverType: "histogram"},
		},
		protocol.CounterTypeInt,
	)

	require.NoError(t, err)
	require.NoError(t, p.Aggregate("test.metric:1|c", testAddr01))
	require.NoError(t, p.Aggregate("test.metric:3|c", testAddr02))
	require.Len(t, p.instrumentsByAddress, 1)

	for k := range p.instrumentsByAddress {
		assert.Equal(t, "1.2.3.4", k.String)
		assert.Equal(t, "udp", k.Network)
	}
	metrics := p.GetMetrics()
	require.Len(t, metrics, 1)

	value := metrics[0].Metrics.
		ResourceMetrics().At(0).
		ScopeMetrics().At(0).
		Metrics().At(0).Sum().DataPoints().At(0).IntValue()

	assert.Equal(t, int64(4), value)
}

func TestStatsDParser_IgnoreHost(t *testing.T) {
	const devVersion = "dev-0.0.1"
	p := &StatsDParser{
		BuildInfo: component.BuildInfo{
			Version: devVersion,
		},
	}
	// Two different source IPs
	testAddr01, _ := net.ResolveUDPAddr("udp", "1.2.3.4:5678")
	testAddr02, _ := net.ResolveUDPAddr("udp", "5.6.7.8:1234")

	err := p.Initialize(true, false, false, false, true,
		[]protocol.TimerHistogramMapping{
			{StatsdType: "timer", ObserverType: "summary"},
			{StatsdType: "histogram", ObserverType: "histogram"},
		},
		protocol.CounterTypeInt,
	)

	require.NoError(t, err)
	require.NoError(t, p.Aggregate("test.metric:1|c", testAddr01))
	require.NoError(t, p.Aggregate("test.metric:3|c", testAddr02))
	// With ignoreHost=true, all metrics should aggregate into a single entry
	require.Len(t, p.instrumentsByAddress, 1)

	// The key should be an empty netAddr
	for k := range p.instrumentsByAddress {
		assert.Empty(t, k.String)
		assert.Empty(t, k.Network)
	}
	metrics := p.GetMetrics()
	require.Len(t, metrics, 1)

	// Values should be aggregated: 1 + 3 = 4
	value := metrics[0].Metrics.
		ResourceMetrics().At(0).
		ScopeMetrics().At(0).
		Metrics().At(0).Sum().DataPoints().At(0).IntValue()

	assert.Equal(t, int64(4), value)
}

func Test_ParseMessageToMetricMultiValue(t *testing.T) {
	tests := []struct {
		name       string
		input      string
		wantValues []multiValue
		wantFloat  float64
		err        error
	}{
		{name: "timing", input: "test.metric:1.5:2:3|ms", wantValues: []multiValue{{value: 1.5}, {value: 2}, {value: 3}}},
		{name: "histogram", input: "test.metric:1:2|h|@0.5|#key:val", wantValues: []multiValue{{value: 1}, {value: 2}}},
		{name: "distribution", input: "test.metric:4:5|d", wantValues: []multiValue{{value: 4}, {value: 5}}},
		{name: "counter", input: "test.metric:1:2|c", wantValues: []multiValue{{value: 1}, {value: 2}}},
		{name: "gauge", input: "test.metric:1:2|g", wantValues: []multiValue{{value: 1}, {value: 2}}},
		{name: "gauge per-value sign", input: "test.metric:5:+1:-2|g", wantValues: []multiValue{{value: 5}, {value: 1, addition: true}, {value: -2, addition: true}}},
		{name: "empty entries skipped", input: "test.metric::1::2:|ms", wantValues: []multiValue{{value: 1}, {value: 2}}},
		{name: "only separators", input: "test.metric:::|ms", err: errEmptyMetricValue},
		{name: "invalid entry", input: "test.metric:1:abc:2|ms", err: errors.New("parse metric value string: abc")},
		{name: "single value unchanged", input: "test.metric:7|ms", wantFloat: 7},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseMessageToMetric(tt.input, false, false)
			if tt.err != nil {
				assert.Equal(t, tt.err, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.wantValues, got.values)
			assert.Equal(t, tt.wantFloat, got.asFloat)
		})
	}
}

func TestStatsDParser_AggregateMultiValue(t *testing.T) {
	p := &StatsDParser{}
	require.NoError(t, p.Initialize(false, false, false, false, false, []protocol.TimerHistogramMapping{
		{StatsdType: "timing", ObserverType: "summary"},
		{StatsdType: "histogram", ObserverType: "summary"},
	}, protocol.CounterTypeInt))
	addr, _ := net.ResolveUDPAddr("udp", "1.2.3.4:5678")

	require.NoError(t, p.Aggregate("statsdTestMetric1:1:2:3|ms|#mykey:myvalue", addr))
	require.NoError(t, p.Aggregate("statsdTestMetric1:4|ms|#mykey:myvalue", addr))
	require.NoError(t, p.Aggregate("statsdTestMetric2:10:20|h|@0.5|#mykey:myvalue", addr))
	assert.EqualError(t, p.Aggregate("statsdTestMetric1:5:NaN|ms|#mykey:myvalue", addr),
		"discarding metric \"statsdTestMetric1\": invalid NaN value")

	summaries := p.instrumentsByAddress[newNetAddr(addr)].summaries
	m1 := summaries[testDescription("statsdTestMetric1", "ms", []string{"mykey"}, []string{"myvalue"})]
	assert.Equal(t, []float64{1, 2, 3, 4}, m1.points)
	assert.Equal(t, []float64{1, 1, 1, 1}, m1.weights)
	m2 := summaries[testDescription("statsdTestMetric2", "h", []string{"mykey"}, []string{"myvalue"})]
	assert.Equal(t, []float64{10, 20}, m2.points)
	assert.Equal(t, []float64{2, 2}, m2.weights)
}

func TestStatsDParser_AggregateMultiValueCounterGauge(t *testing.T) {
	p := &StatsDParser{}
	require.NoError(t, p.Initialize(false, false, false, false, false, nil, protocol.CounterTypeInt))
	addr, _ := net.ResolveUDPAddr("udp", "1.2.3.4:5678")

	require.NoError(t, p.Aggregate("counter:1:2:3|c|#mykey:myvalue", addr))
	require.NoError(t, p.Aggregate("counter:4:5|c|@0.5|#mykey:myvalue", addr))
	require.NoError(t, p.Aggregate("gauge:5:7|g|#mykey:myvalue", addr))
	require.NoError(t, p.Aggregate("relgauge:10:+2:-3|g|#mykey:myvalue", addr))

	instruments := p.instrumentsByAddress[newNetAddr(addr)]
	counter := instruments.counters[testDescription("counter", "c", []string{"mykey"}, []string{"myvalue"})]
	assert.Equal(t, int64(24), counter.Metrics().At(0).Sum().DataPoints().At(0).IntValue())
	gauge := instruments.gauges[testDescription("gauge", "g", []string{"mykey"}, []string{"myvalue"})]
	assert.Equal(t, 7.0, gauge.Metrics().At(0).Gauge().DataPoints().At(0).DoubleValue())
	relGauge := instruments.gauges[testDescription("relgauge", "g", []string{"mykey"}, []string{"myvalue"})]
	assert.Equal(t, 9.0, relGauge.Metrics().At(0).Gauge().DataPoints().At(0).DoubleValue())
}

func TestStatsDParser_DiscardInvalidValues(t *testing.T) {
	p := &StatsDParser{}
	assert.NoError(t, p.Initialize(false, false, false, false, false, nil, protocol.CounterTypeInt))
	addr, _ := net.ResolveUDPAddr("udp", "1.2.3.4:5678")
	// Test that NaN and infinite values return errors for all metric types
	invalidTestCases := []struct {
		packet      string
		expectedErr string
	}{
		{"test.counter:NaN|c", "discarding metric \"test.counter\": invalid NaN value"},
		{"test.gauge:+Inf|g", "discarding metric \"test.gauge\": invalid infinite value"},
		{"test.timer:-Inf|ms", "discarding metric \"test.timer\": invalid infinite value"},
		{"test.histogram:NaN|h", "discarding metric \"test.histogram\": invalid NaN value"},
	}

	for _, tc := range invalidTestCases {
		err := p.Aggregate(tc.packet, addr)
		assert.EqualError(t, err, tc.expectedErr)
	}

	// Test that valid values are processed normally
	assert.NoError(t, p.Aggregate("test.valid:42.5|g", addr))

	// Only the valid value should remain, invalid ones should be discarded
	metrics := p.GetMetrics()
	assert.Len(t, metrics, 1)

	// Verify the valid metric was processed
	resourceMetrics := metrics[0].Metrics.ResourceMetrics()
	assert.Equal(t, 1, resourceMetrics.Len())
	scopeMetrics := resourceMetrics.At(0).ScopeMetrics()
	assert.Equal(t, 1, scopeMetrics.Len())
	gaugeMetrics := scopeMetrics.At(0).Metrics()
	assert.Equal(t, 1, gaugeMetrics.Len())
	assert.Equal(t, "test.valid", gaugeMetrics.At(0).Name())
}

func TestStatsDParser_DiscardInvalidUTF8(t *testing.T) {
	p := &StatsDParser{}
	require.NoError(t, p.Initialize(false, true, false, false, false, nil, protocol.CounterTypeInt))
	addr, err := net.ResolveUDPAddr("udp", "1.2.3.4:5678")
	require.NoError(t, err)

	invalidPackets := []struct {
		name   string
		packet string
	}{
		{name: "counter metric name", packet: "bad\xff.counter:1|c"},
		{name: "gauge metric name", packet: "bad\xff.gauge:42|g"},
		{name: "histogram metric name", packet: "bad\xff.hist:10|h"},
		{name: "timer metric name", packet: "bad\xff.timer:15|ms"},
		{name: "distribution metric name", packet: "bad\xff.dist:5|d"},
		{name: "tag key", packet: "valid.with_bad_tag_key:1|c|#bad\xffkey:val"},
		{name: "tag value", packet: "valid.with_bad_tag_val:1|c|#key:bad\xffval"},
		{name: "simple tag", packet: "valid.with_bad_simple_tag:1|c|#bad\xfftag"},
		{name: "container id", packet: "valid.with_bad_cid:1|c|c:bad\xffcid"},
	}

	for _, tc := range invalidPackets {
		t.Run(tc.name, func(t *testing.T) {
			aggErr := p.Aggregate(tc.packet, addr)
			require.Error(t, aggErr)
			assert.True(t, utf8.ValidString(aggErr.Error()))
		})
	}

	require.NoError(t, p.Aggregate("valid.counter:2|c|#env:prod", addr))
	require.NoError(t, p.Aggregate("valid.gauge:42.5|g", addr))
	require.NoError(t, p.Aggregate("valid.ütf8:3|c|#règion:日本語", addr))

	batches := p.GetMetrics()
	require.Len(t, batches, 1)
	assert.Equal(t, 3, batches[0].Metrics.MetricCount())

	scopeMetrics := batches[0].Metrics.ResourceMetrics().At(0).ScopeMetrics()
	var names []string
	for i := 0; i < scopeMetrics.Len(); i++ {
		metrics := scopeMetrics.At(i).Metrics()
		for j := 0; j < metrics.Len(); j++ {
			m := metrics.At(j)
			assert.True(t, utf8.ValidString(m.Name()))
			names = append(names, m.Name())
		}
	}
	assert.ElementsMatch(t, []string{"valid.counter", "valid.gauge", "valid.ütf8"}, names)

	marshaler := &pmetric.ProtoMarshaler{}
	buf, err := marshaler.MarshalMetrics(batches[0].Metrics)
	require.NoError(t, err)
	unmarshaler := &pmetric.ProtoUnmarshaler{}
	_, err = unmarshaler.UnmarshalMetrics(buf)
	require.NoError(t, err)
}

func TestMultiValueMetrics(t *testing.T) {
	addr := &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: 8125}

	t.Run("counter with tags and sample rate", func(t *testing.T) {
		p := &StatsDParser{}
		require.NoError(t, p.Initialize(true, false, true, false, false, nil, protocol.CounterTypeInt))

		// (2 + 4 + 6) / 0.5 = 24, then + (1 + 3) / 0.5 = 8 => 32
		require.NoError(t, p.Aggregate("req.count:2:4:6|c|@0.5|#env:prod,service:api", addr))
		require.NoError(t, p.Aggregate("req.count:1:3|c|@0.5|#env:prod,service:api", addr))

		batches := p.GetMetrics()
		require.Len(t, batches, 1)
		sm := batches[0].Metrics.ResourceMetrics().At(0).ScopeMetrics()
		require.Equal(t, 1, sm.Len())
		dp := sm.At(0).Metrics().At(0).Sum().DataPoints().At(0)
		assert.Equal(t, int64(32), dp.IntValue())
		envVal, ok := dp.Attributes().Get("env")
		require.True(t, ok)
		assert.Equal(t, "prod", envVal.Str())
	})

	t.Run("fractional counter values aggregate individually", func(t *testing.T) {
		p := &StatsDParser{}
		require.NoError(t, p.Initialize(true, false, true, false, false, nil, protocol.CounterTypeInt))

		// Each 1.6 truncates to 1 individually: 1 + 1 = 2 (not int64(1.6 + 1.6) = 3).
		require.NoError(t, p.Aggregate("req.frac:1.6:1.6|c|#env:prod", addr))

		batches := p.GetMetrics()
		require.Len(t, batches, 1)
		sm := batches[0].Metrics.ResourceMetrics().At(0).ScopeMetrics()
		require.Equal(t, 1, sm.Len())
		dp := sm.At(0).Metrics().At(0).Sum().DataPoints().At(0)
		assert.Equal(t, int64(2), dp.IntValue())
	})

	t.Run("gauge mixing absolute and relative values", func(t *testing.T) {
		p := &StatsDParser{}
		require.NoError(t, p.Initialize(true, false, true, false, false, nil, protocol.CounterTypeInt))

		// 10 overwritten by 20, then +5 -3 => 22
		require.NoError(t, p.Aggregate("cpu.usage:10:20:+5:-3|g|#host:web1", addr))
		// Pure relative deltas on a fresh gauge: +5 +10 -2 => 13
		require.NoError(t, p.Aggregate("mem.delta:+5:+10:-2|g|#host:web1", addr))
		// Multi-value relative deltas applied to an already-existing gauge: 13 + 10 - 5 => 18
		require.NoError(t, p.Aggregate("mem.delta:+10:-5|g|#host:web1", addr))

		batches := p.GetMetrics()
		require.Len(t, batches, 1)
		sm := batches[0].Metrics.ResourceMetrics().At(0).ScopeMetrics()
		require.Equal(t, 2, sm.Len())

		vals := map[string]float64{}
		for i := 0; i < sm.Len(); i++ {
			m := sm.At(i).Metrics().At(0)
			vals[m.Name()] = m.Gauge().DataPoints().At(0).DoubleValue()
		}
		assert.Equal(t, 22.0, vals["cpu.usage"])
		assert.Equal(t, 18.0, vals["mem.delta"])
	})

	t.Run("histogram and summary multi-value with tags", func(t *testing.T) {
		p := &StatsDParser{}
		mappings := []protocol.TimerHistogramMapping{
			{StatsdType: protocol.HistogramTypeName, ObserverType: protocol.HistogramObserver},
			{StatsdType: protocol.TimingTypeName, ObserverType: protocol.SummaryObserver},
		}
		require.NoError(t, p.Initialize(true, false, true, false, false, mappings, protocol.CounterTypeInt))

		// Sample rate 0.5 scales each observation weight by 2:
		// count = 3 * 2 = 6, sum = (10 + 20 + 30) * 2 = 120.
		require.NoError(t, p.Aggregate("latency.hist:10:20:30|h|@0.5|#route:/items", addr))
		// count = 3 * 2 = 6, sum = (5 + 15 + 25) * 2 = 90.
		require.NoError(t, p.Aggregate("latency.timer:5:15:25|ms|@0.5|#route:/items", addr))

		batches := p.GetMetrics()
		require.Len(t, batches, 1)
		sm := batches[0].Metrics.ResourceMetrics().At(0).ScopeMetrics()
		require.Equal(t, 2, sm.Len())

		for i := 0; i < sm.Len(); i++ {
			m := sm.At(i).Metrics().At(0)
			switch m.Name() {
			case "latency.hist":
				require.Equal(t, pmetric.MetricTypeExponentialHistogram, m.Type())
				dp := m.ExponentialHistogram().DataPoints().At(0)
				assert.Equal(t, uint64(6), dp.Count())
				assert.Equal(t, 120.0, dp.Sum())
			case "latency.timer":
				require.Equal(t, pmetric.MetricTypeSummary, m.Type())
				dp := m.Summary().DataPoints().At(0)
				assert.Equal(t, uint64(6), dp.Count())
				assert.Equal(t, 90.0, dp.Sum())
			}
		}
	})

	t.Run("invalid value aborts entire multi-value line atomically", func(t *testing.T) {
		p := &StatsDParser{}
		require.NoError(t, p.Initialize(true, false, true, false, false, nil, protocol.CounterTypeInt))

		require.Error(t, p.Aggregate("bad.counter:1:NaN:3|c|#env:prod", addr))
		assert.Empty(t, p.GetMetrics())
	})
}

func TestStatsDParser_HistogramMaxSizePerType(t *testing.T) {
	// Values spanning 1.5..512.5 fit in 10 buckets only at scale 0,
	// and in 160 buckets at scale 4.
	values := []string{"1.5", "2.5", "4.5", "8.5", "16.5", "32.5", "64.5", "128.5", "256.5", "512.5"}

	timingMapping := protocol.TimerHistogramMapping{
		StatsdType:   protocol.TimingTypeName,
		ObserverType: protocol.HistogramObserver,
		Histogram:    protocol.HistogramConfig{MaxSize: 160},
	}
	observedMapping := func(statsdType protocol.TypeName) protocol.TimerHistogramMapping {
		return protocol.TimerHistogramMapping{
			StatsdType:   statsdType,
			ObserverType: protocol.HistogramObserver,
			Histogram:    protocol.HistogramConfig{MaxSize: 10},
		}
	}

	tests := []struct {
		name       string
		mapping    []protocol.TimerHistogramMapping
		statsdType string
	}{
		{
			name:       "histogram after timing",
			mapping:    []protocol.TimerHistogramMapping{timingMapping, observedMapping(protocol.HistogramTypeName)},
			statsdType: "h",
		},
		{
			name:       "histogram before timing",
			mapping:    []protocol.TimerHistogramMapping{observedMapping(protocol.HistogramTypeName), timingMapping},
			statsdType: "h",
		},
		{
			name:       "distribution after timing",
			mapping:    []protocol.TimerHistogramMapping{timingMapping, observedMapping(protocol.DistributionTypeName)},
			statsdType: "d",
		},
	}

	addr, _ := net.ResolveUDPAddr("udp", "1.2.3.4:5678")
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := &StatsDParser{}
			require.NoError(t, p.Initialize(false, false, false, false, false, tt.mapping, protocol.CounterTypeInt))

			for _, v := range values {
				require.NoError(t, p.Aggregate("observed.metric:"+v+"|"+tt.statsdType, addr))
				require.NoError(t, p.Aggregate("timer.metric:"+v+"|ms", addr))
			}

			batches := p.GetMetrics()
			require.Len(t, batches, 1)
			scales := map[string]int32{}
			scopeMetrics := batches[0].Metrics.ResourceMetrics().At(0).ScopeMetrics()
			for i := range scopeMetrics.Len() {
				metrics := scopeMetrics.At(i).Metrics()
				for j := range metrics.Len() {
					m := metrics.At(j)
					require.Equal(t, pmetric.MetricTypeExponentialHistogram, m.Type())
					scales[m.Name()] = m.ExponentialHistogram().DataPoints().At(0).Scale()
				}
			}

			require.Len(t, scales, 2)
			assert.Equal(t, int32(0), scales["observed.metric"], "%s must use its own max_size (10)", tt.statsdType)
			assert.Equal(t, int32(4), scales["timer.metric"], "timer must keep its own max_size (160)")
		})
	}
}
