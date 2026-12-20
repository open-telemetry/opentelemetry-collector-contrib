// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package splunk

import (
	"strings"
	"testing"

	"github.com/goccy/go-json"
	"github.com/stretchr/testify/assert"
)

func TestGetValues(t *testing.T) {
	metric := Event{
		Fields: map[string]any{},
	}
	assert.Equal(t, map[string]any{}, metric.GetMetricValues())
	metric.Fields["metric_name:x"] = "y"
	assert.Equal(t, map[string]any{"x": "y"}, metric.GetMetricValues())
	metric.Fields["metric_name:foo"] = "bar"
	assert.Equal(t, map[string]any{"x": "y", "foo": "bar"}, metric.GetMetricValues())
	metric.Fields["metric_name:foo2"] = "foobar"
	assert.Equal(t, map[string]any{"x": "y", "foo": "bar", "foo2": "foobar"}, metric.GetMetricValues())
	metric.Fields["metric_name:foo:123_456.Bar"] = "quux"
	assert.Equal(t, map[string]any{"x": "y", "foo": "bar", "foo2": "foobar", "foo:123_456.Bar": "quux"}, metric.GetMetricValues())
	// fields that aren't allowed
	metric.Fields["metric_name:foo bar"] = "baz"             // contains space
	metric.Fields["metric_name:foo?"] = "baz"                // illegal character
	metric.Fields["metric_name:1stfoo"] = "baz"              // starts with number
	metric.Fields["metric_name:_foo"] = "baz"                // starts with underscore
	metric.Fields["metric_name:foo_metric_name:bar"] = "baz" // name contains "metric_name"
	assert.Equal(t, map[string]any{"x": "y", "foo": "bar", "foo2": "foobar", "foo:123_456.Bar": "quux"}, metric.GetMetricValues())
}

func TestSingleValue(t *testing.T) {
	metric := Event{
		Fields: map[string]any{
			"metric_name": "foo",
			"_value":      123,
		},
	}
	assert.Equal(t, map[string]any{"foo": 123}, metric.GetMetricValues())
}

func TestNonStringMetricName(t *testing.T) {
	for _, name := range []any{float64(123), true, nil} {
		ev := Event{
			Event:  "any value",
			Fields: map[string]any{"metric_name": name, "_value": 1},
		}
		assert.Empty(t, ev.GetMetricValues())
		assert.False(t, ev.IsMetric())

		ev.Fields["metric_name:foo"] = 2
		assert.Equal(t, map[string]any{"foo": 2}, ev.GetMetricValues())
		assert.True(t, ev.IsMetric())
	}
}

func TestIsMetric(t *testing.T) {
	ev := Event{
		Event: map[string]any{},
	}
	assert.False(t, ev.IsMetric())
	metric := Event{
		Event: "metric",
	}
	assert.True(t, metric.IsMetric())
	metric = Event{
		Event: "",
		Fields: map[string]any{
			"metric_name": "foo",
			"_value":      123,
		},
	}
	assert.True(t, metric.IsMetric())
	metric = Event{
		Event: "any value",
		Fields: map[string]any{
			"metric_name": "foo",
			"_value":      123,
		},
	}
	assert.True(t, metric.IsMetric())
	arr := Event{
		Event: []any{"foo", "bar"},
	}
	assert.False(t, arr.IsMetric())
	yo := Event{
		Event: "yo",
	}
	assert.False(t, yo.IsMetric())
}

func TestIsMetric_WithoutEventField(t *testing.T) {
	fieldsOnly := Event{
		Fields: map[string]any{
			"foo": "bar",
		},
	}
	assert.False(t, fieldsOnly.IsMetric())
	fieldsWithMetrics := Event{
		Fields: map[string]any{
			"foo":             "bar",
			"metric_name:foo": 123,
			"foobar":          "foobar",
		},
	}
	assert.True(t, fieldsWithMetrics.IsMetric())
}

func TestDecodeJsonWithNoTime(t *testing.T) {
	dec := json.NewDecoder(strings.NewReader("{\"event\":\"hello\"}"))

	dec.More()
	var msg Event
	err := dec.Decode(&msg)
	assert.NoError(t, err)
	assert.Zero(t, msg.Time)
}

func TestDecodeJsonWithNumberTime(t *testing.T) {
	dec := json.NewDecoder(strings.NewReader("{\"time\":1610760752.606,\"event\":\"hello\"}"))

	dec.More()
	var msg Event
	err := dec.Decode(&msg)
	assert.NoError(t, err)
	assert.Equal(t, 1610760752.606, msg.Time)
}

func TestDecodeJsonWithStringTime(t *testing.T) {
	dec := json.NewDecoder(strings.NewReader("{\"time\":\"1610760752.606\",\"event\":\"hello\"}"))

	dec.More()
	var msg Event
	err := dec.Decode(&msg)
	assert.NoError(t, err)
	assert.Equal(t, 1610760752.606, msg.Time)
}

func TestDecodeJsonWithInvalidStringTime(t *testing.T) {
	dec := json.NewDecoder(strings.NewReader("{\"time\":\"1610760752.606\\\"\",\"event\":\"hello\"}"))

	dec.More()
	var msg Event
	err := dec.Decode(&msg)
	assert.Error(t, err)
}

func TestDecodeJsonWithInvalidNumberStringTime(t *testing.T) {
	dec := json.NewDecoder(strings.NewReader("{\"time\":\"0xdeadbeef\",\"event\":\"hello\"}"))

	dec.More()
	var msg Event
	err := dec.Decode(&msg)
	assert.Error(t, err)
}

func TestDecodeJsonWithInvalidNumberTime(t *testing.T) {
	dec := json.NewDecoder(strings.NewReader("{\"time\":1e1024,\"event\":\"hello\"}"))

	dec.More()
	var msg Event
	err := dec.Decode(&msg)
	assert.Error(t, err)
}

func TestNanoToEpochSeconds(t *testing.T) {
	// zero timestamp returns zero
	assert.Zero(t, nanoToEpochSeconds(0))
	// small values: float64 has enough precision to represent all 9 decimal places
	assert.Equal(t, 1.001, nanoToEpochSeconds(1001000000))
	assert.Equal(t, 1.00199, nanoToEpochSeconds(1001990000))
	assert.Equal(t, 32.001000345, nanoToEpochSeconds(32001000345))
	assert.Equal(t, 32.001999345, nanoToEpochSeconds(32001999345))
	// real epoch timestamp: float64 has ~16 significant digits, so precision is
	// limited to microseconds (6 decimal places) for current epoch values (~1.7e9 seconds)
	assert.Equal(t, 1574092046.0111234, nanoToEpochSeconds(1574092046011123456))
}
