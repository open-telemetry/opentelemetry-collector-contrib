// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package traces

import (
	"context"
	"fmt"
	"regexp"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/cmd/telemetrygen/internal/config"
	types "github.com/open-telemetry/opentelemetry-collector-contrib/cmd/telemetrygen/pkg"
)

const (
	telemetryAttrKeyOne       = "k1"
	telemetryAttrKeyTwo       = "k2"
	telemetryAttrValueOne     = "v1"
	telemetryAttrValueTwo     = "v2"
	telemetryAttrIntKeyOne    = "intKey1"
	telemetryAttrIntValueOne  = 1
	telemetryAttrBoolKeyOne   = "boolKey1"
	telemetryAttrBoolValueOne = true
)

func TestFixedNumberOfTraces(t *testing.T) {
	// prepare
	syncer := &mockSyncer{}

	tracerProvider := sdktrace.NewTracerProvider()
	sp := sdktrace.NewSimpleSpanProcessor(syncer)
	tracerProvider.RegisterSpanProcessor(sp)
	otel.SetTracerProvider(tracerProvider)

	cfg := &Config{
		Config: config.Config{
			WorkerCount: 1,
		},
		NumTraces: 1,
	}

	// test
	require.NoError(t, run(cfg, zap.NewNop()))

	// verify
	assert.Len(t, syncer.spans, 2) // each trace has two spans
}

func TestNumberOfSpans(t *testing.T) {
	// prepare
	syncer := &mockSyncer{}

	tracerProvider := sdktrace.NewTracerProvider()
	sp := sdktrace.NewSimpleSpanProcessor(syncer)
	tracerProvider.RegisterSpanProcessor(sp)
	otel.SetTracerProvider(tracerProvider)

	cfg := &Config{
		Config: config.Config{
			WorkerCount: 1,
		},
		NumTraces:     1,
		NumChildSpans: 5,
	}
	expectedNumSpans := cfg.NumChildSpans + 1 // each trace has 1 + NumChildSpans spans

	// test
	require.NoError(t, run(cfg, zap.NewNop()))

	// verify
	assert.Len(t, syncer.spans, expectedNumSpans)
}

func TestDurationInf(t *testing.T) {
	cfg := &Config{
		Config: config.Config{
			TotalDuration: types.DurationWithInf(-1),
		},
		NumTraces:     1,
		NumChildSpans: 5,
	}

	// test
	require.NoError(t, run(cfg, zap.NewNop()))
}

func TestRateOfSpans(t *testing.T) {
	// prepare
	syncer := &mockSyncer{}

	tracerProvider := sdktrace.NewTracerProvider()
	sp := sdktrace.NewSimpleSpanProcessor(syncer)
	tracerProvider.RegisterSpanProcessor(sp)
	otel.SetTracerProvider(tracerProvider)

	cfg := &Config{
		Config: config.Config{
			Rate:          10,
			TotalDuration: types.DurationWithInf(time.Second / 2),
			WorkerCount:   1,
		},
	}

	// sanity check
	require.Empty(t, syncer.spans)

	// test
	require.NoError(t, run(cfg, zap.NewNop()))

	// verify
	// the minimum acceptable number of spans for the rate of 10/sec for half a second
	assert.GreaterOrEqual(t, len(syncer.spans), 6, "there should have been more than 6 spans, had %d", len(syncer.spans))
	// the maximum acceptable number of spans for the rate of 10/sec for half a second
	assert.LessOrEqual(t, len(syncer.spans), 20, "there should have been less than 20 spans, had %d", len(syncer.spans))
}

func TestSpanDuration(t *testing.T) {
	// prepare
	syncer := &mockSyncer{}

	tracerProvider := sdktrace.NewTracerProvider()
	sp := sdktrace.NewSimpleSpanProcessor(syncer)
	tracerProvider.RegisterSpanProcessor(sp)
	otel.SetTracerProvider(tracerProvider)

	targetDuration := 1 * time.Second
	cfg := &Config{
		Config: config.Config{
			Rate:          10,
			TotalDuration: types.DurationWithInf(time.Second / 2),
			WorkerCount:   1,
		},
		SpanDuration: targetDuration,
	}

	// sanity check
	require.Empty(t, syncer.spans)

	// test
	require.NoError(t, run(cfg, zap.NewNop()))

	for _, span := range syncer.spans {
		startTime, endTime := span.StartTime(), span.EndTime()
		spanDuration := endTime.Sub(startTime)
		assert.Equal(t, targetDuration, spanDuration)
	}
}

func TestUnthrottled(t *testing.T) {
	// prepare
	syncer := &mockSyncer{}

	tracerProvider := sdktrace.NewTracerProvider()
	sp := sdktrace.NewSimpleSpanProcessor(syncer)
	tracerProvider.RegisterSpanProcessor(sp)
	otel.SetTracerProvider(tracerProvider)

	cfg := &Config{
		Config: config.Config{
			TotalDuration: types.DurationWithInf(50 * time.Millisecond),
			WorkerCount:   1,
		},
	}

	// sanity check
	require.Empty(t, syncer.spans)

	// test
	require.NoError(t, run(cfg, zap.NewNop()))

	// verify
	// the minimum acceptable number of spans -- the real number should be > 10k, but CI env might be slower
	assert.Greater(t, len(syncer.spans), 100, "there should have been more than 100 spans, had %d", len(syncer.spans))
}

func TestSpanKind(t *testing.T) {
	// prepare
	syncer := &mockSyncer{}

	tracerProvider := sdktrace.NewTracerProvider()
	sp := sdktrace.NewSimpleSpanProcessor(syncer)
	tracerProvider.RegisterSpanProcessor(sp)
	otel.SetTracerProvider(tracerProvider)

	cfg := &Config{
		Config: config.Config{
			WorkerCount: 1,
		},
		NumTraces: 1,
	}

	// test
	require.NoError(t, run(cfg, zap.NewNop()))

	// verify that the default Span Kind is being overridden
	for _, span := range syncer.spans {
		assert.NotEqual(t, trace.SpanKindInternal, span.SpanKind())
	}
}

func TestSpanStatuses(t *testing.T) {
	tests := []struct {
		inputStatus string
		spanStatus  codes.Code
		validInput  bool
	}{
		{inputStatus: `Unset`, spanStatus: codes.Unset, validInput: true},
		{inputStatus: `Error`, spanStatus: codes.Error, validInput: true},
		{inputStatus: `Ok`, spanStatus: codes.Ok, validInput: true},
		{inputStatus: `unset`, spanStatus: codes.Unset, validInput: true},
		{inputStatus: `error`, spanStatus: codes.Error, validInput: true},
		{inputStatus: `ok`, spanStatus: codes.Ok, validInput: true},
		{inputStatus: `UNSET`, spanStatus: codes.Unset, validInput: true},
		{inputStatus: `ERROR`, spanStatus: codes.Error, validInput: true},
		{inputStatus: `OK`, spanStatus: codes.Ok, validInput: true},
		{inputStatus: `0`, spanStatus: codes.Unset, validInput: true},
		{inputStatus: `1`, spanStatus: codes.Error, validInput: true},
		{inputStatus: `2`, spanStatus: codes.Ok, validInput: true},
		{inputStatus: `Foo`, spanStatus: codes.Unset, validInput: false},
		{inputStatus: `-1`, spanStatus: codes.Unset, validInput: false},
		{inputStatus: `3`, spanStatus: codes.Unset, validInput: false},
		{inputStatus: `Err`, spanStatus: codes.Unset, validInput: false},
	}

	for _, tt := range tests {
		t.Run(fmt.Sprintf("inputStatus=%s", tt.inputStatus), func(t *testing.T) {
			syncer := &mockSyncer{}

			tracerProvider := sdktrace.NewTracerProvider()
			sp := sdktrace.NewSimpleSpanProcessor(syncer)
			tracerProvider.RegisterSpanProcessor(sp)
			otel.SetTracerProvider(tracerProvider)

			cfg := &Config{
				Config: config.Config{
					WorkerCount: 1,
				},
				NumTraces:  1,
				StatusCode: tt.inputStatus,
			}

			// test the program given input, including erroneous inputs
			if tt.validInput {
				require.NoError(t, run(cfg, zap.NewNop()))
				// verify that the default the span status is set as expected
				for _, span := range syncer.spans {
					assert.Equalf(t, span.Status().Code, tt.spanStatus, "span status: %v and expected status %v", span.Status().Code, tt.spanStatus)
				}
			} else {
				require.Error(t, run(cfg, zap.NewNop()))
			}
		})
	}
}

func TestSpansWithNoAttrs(t *testing.T) {
	// prepare
	syncer := &mockSyncer{}

	tracerProvider := sdktrace.NewTracerProvider()
	sp := sdktrace.NewSimpleSpanProcessor(syncer)
	tracerProvider.RegisterSpanProcessor(sp)
	otel.SetTracerProvider(tracerProvider)

	cfg := configWithNoAttributes(2, "")

	// test
	require.NoError(t, run(cfg, zap.NewNop()))

	// verify
	assert.Len(t, syncer.spans, 4) // each trace has two spans
	for _, span := range syncer.spans {
		attributes := span.Attributes()
		assert.Len(t, attributes, 2, "it shouldn't have more than 2 fixed attributes")
	}
}

func TestSpansWithOneAttrs(t *testing.T) {
	// prepare
	syncer := &mockSyncer{}

	tracerProvider := sdktrace.NewTracerProvider()
	sp := sdktrace.NewSimpleSpanProcessor(syncer)
	tracerProvider.RegisterSpanProcessor(sp)
	otel.SetTracerProvider(tracerProvider)

	cfg := configWithOneAttribute(2, "")

	// test
	require.NoError(t, run(cfg, zap.NewNop()))

	// verify
	assert.Len(t, syncer.spans, 4) // each trace has two spans
	for _, span := range syncer.spans {
		attributes := span.Attributes()
		assert.Len(t, attributes, 3, "it should have more than 3 attributes")
	}
}

func TestSpansWithMapAttrs(t *testing.T) {
	// prepare
	syncer := &mockSyncer{}

	tracerProvider := sdktrace.NewTracerProvider()
	sp := sdktrace.NewSimpleSpanProcessor(syncer)
	tracerProvider.RegisterSpanProcessor(sp)
	otel.SetTracerProvider(tracerProvider)

	cfg := configWithMapAttribute(2, "")

	// test
	require.NoError(t, run(cfg, zap.NewNop()))

	// verify
	assert.Len(t, syncer.spans, 4) // each trace has two spans
	for _, span := range syncer.spans {
		found := false
		for _, attr := range span.Attributes() {
			if attr.Key == "kubernetes" {
				found = true
				assert.Equal(t, expectedMapAttributeValue(), attr.Value)
			}
		}
		assert.True(t, found, "map attribute should be present")
	}
}

func TestSpansWithMultipleAttrs(t *testing.T) {
	// prepare
	syncer := &mockSyncer{}

	tracerProvider := sdktrace.NewTracerProvider()
	sp := sdktrace.NewSimpleSpanProcessor(syncer)
	tracerProvider.RegisterSpanProcessor(sp)
	otel.SetTracerProvider(tracerProvider)

	cfg := configWithMultipleAttributes(2, "")

	// test
	require.NoError(t, run(cfg, zap.NewNop()))

	// verify
	assert.Len(t, syncer.spans, 4) // each trace has two spans
	for _, span := range syncer.spans {
		attributes := span.Attributes()
		assert.Len(t, attributes, 6, "it must have multiple attributes here")
		for _, attr := range attributes {
			if attr.Key == telemetryAttrKeyOne {
				assert.Equal(t, telemetryAttrValueOne, attr.Value.AsString())
			}
			if attr.Key == telemetryAttrKeyTwo {
				assert.Equal(t, telemetryAttrValueTwo, attr.Value.AsString())
			}
			if attr.Key == telemetryAttrIntKeyOne {
				assert.Equal(t, int64(telemetryAttrIntValueOne), attr.Value.AsInt64())
			}
			if attr.Key == telemetryAttrBoolKeyOne {
				assert.Equal(t, telemetryAttrBoolValueOne, attr.Value.AsBool())
			}
		}
	}
}

func TestSpanVariation(t *testing.T) {
	// prepare
	syncer := &mockSyncer{}

	tracerProvider := sdktrace.NewTracerProvider()
	sp := sdktrace.NewSimpleSpanProcessor(syncer)
	tracerProvider.RegisterSpanProcessor(sp)
	otel.SetTracerProvider(tracerProvider)

	numTraces := 20
	cfg := &Config{
		Config: config.Config{
			WorkerCount: 1,
		},
		NumTraces:             numTraces,
		NumChildSpans:         5,
		NumChildSpanVariation: 4,
	}

	// test
	require.NoError(t, run(cfg, zap.NewNop()))

	// verify
	traces := map[trace.TraceID][]sdktrace.ReadOnlySpan{}
	for _, span := range syncer.spans {
		traceID := span.SpanContext().TraceID()
		traces[traceID] = append(traces[traceID], span)
	}
	require.Len(t, traces, numTraces)

	distinctNumSpans := map[int]bool{}
	for _, traceSpans := range traces {
		// each trace has 1 parent span plus at least 1 and at most child-spans + span-variation child spans
		assert.GreaterOrEqual(t, len(traceSpans), 2, "each trace should have at least one child span")
		assert.LessOrEqual(t, len(traceSpans), cfg.NumChildSpans+cfg.NumChildSpanVariation+1, "each trace should have at most 1 + child-spans + span-variation spans")
		distinctNumSpans[len(traceSpans)] = true
	}
	assert.Greater(t, len(distinctNumSpans), 1, "the number of spans per trace should vary between traces")
}

func TestSpanDurationVariation(t *testing.T) {
	// prepare
	syncer := &mockSyncer{}

	tracerProvider := sdktrace.NewTracerProvider()
	sp := sdktrace.NewSimpleSpanProcessor(syncer)
	tracerProvider.RegisterSpanProcessor(sp)
	otel.SetTracerProvider(tracerProvider)

	targetDuration := 1 * time.Second
	cfg := &Config{
		Config: config.Config{
			WorkerCount: 1,
		},
		NumTraces:             10,
		SpanDuration:          targetDuration,
		SpanDurationVariation: true,
	}

	// test
	require.NoError(t, run(cfg, zap.NewNop()))

	// verify
	durations := map[time.Duration]bool{}
	for _, span := range syncer.spans {
		spanDuration := span.EndTime().Sub(span.StartTime())
		assert.GreaterOrEqual(t, spanDuration, time.Duration(0), "span duration should not be negative")
		assert.LessOrEqual(t, spanDuration, targetDuration, "span duration should not exceed the configured span duration")
		durations[spanDuration] = true
	}
	assert.Greater(t, len(durations), 1, "span durations should vary between spans")
}

func TestSpanNameRandomization(t *testing.T) {
	// prepare
	syncer := &mockSyncer{}

	tracerProvider := sdktrace.NewTracerProvider()
	sp := sdktrace.NewSimpleSpanProcessor(syncer)
	tracerProvider.RegisterSpanProcessor(sp)
	otel.SetTracerProvider(tracerProvider)

	cfg := &Config{
		Config: config.Config{
			WorkerCount: 1,
		},
		NumTraces:             5,
		NumChildSpans:         2,
		SpanNameRandomization: true,
	}

	// test
	require.NoError(t, run(cfg, zap.NewNop()))

	// verify
	parentNameRe := regexp.MustCompile(`^lets-go-([0-9a-f])$`)
	childNameRe := regexp.MustCompile(`^okey-dokey-\d+-([0-9a-f])$`)
	suffixes := map[string]bool{}
	for _, span := range syncer.spans {
		name := span.Name()
		match := parentNameRe.FindStringSubmatch(name)
		if match == nil {
			match = childNameRe.FindStringSubmatch(name)
		}
		require.NotNil(t, match, "span name %q should be a parent or child name with a single hex digit suffix", name)
		suffixes[match[1]] = true
	}
	assert.Greater(t, len(suffixes), 1, "span name suffixes should vary between spans")
}

func TestErrorSpanPercentage(t *testing.T) {
	t.Run("all spans are errors at 100 percent", func(t *testing.T) {
		// prepare
		syncer := &mockSyncer{}

		tracerProvider := sdktrace.NewTracerProvider()
		sp := sdktrace.NewSimpleSpanProcessor(syncer)
		tracerProvider.RegisterSpanProcessor(sp)
		otel.SetTracerProvider(tracerProvider)

		cfg := &Config{
			Config: config.Config{
				WorkerCount: 1,
			},
			NumTraces:           5,
			ErrorSpanPercentage: 100,
		}

		// test
		require.NoError(t, run(cfg, zap.NewNop()))

		// verify
		require.NotEmpty(t, syncer.spans)
		for _, span := range syncer.spans {
			assert.Equal(t, codes.Error, span.Status().Code, "all spans should be marked as error")
		}
	})

	t.Run("some spans are errors at 50 percent", func(t *testing.T) {
		// prepare
		syncer := &mockSyncer{}

		tracerProvider := sdktrace.NewTracerProvider()
		sp := sdktrace.NewSimpleSpanProcessor(syncer)
		tracerProvider.RegisterSpanProcessor(sp)
		otel.SetTracerProvider(tracerProvider)

		cfg := &Config{
			Config: config.Config{
				WorkerCount: 1,
			},
			NumTraces:           100,
			ErrorSpanPercentage: 50,
		}

		// test
		require.NoError(t, run(cfg, zap.NewNop()))

		// verify
		numErrorSpans := 0
		for _, span := range syncer.spans {
			if span.Status().Code == codes.Error {
				numErrorSpans++
			}
		}
		assert.Positive(t, numErrorSpans, "there should be at least one error span")
		assert.Less(t, numErrorSpans, len(syncer.spans), "there should be at least one non-error span")
	})
}

func TestValidate(t *testing.T) {
	tests := []struct {
		name           string
		cfg            *Config
		wantErrMessage string
	}{
		{
			name: "No duration, NumTraces, or Continuous",
			cfg: &Config{
				Config: config.Config{
					WorkerCount: 1,
				},
			},
			wantErrMessage: "either `traces` or `duration` must be greater than 0",
		},
		{
			name: "Span variation greater than child spans",
			cfg: &Config{
				Config: config.Config{
					WorkerCount: 1,
				},
				NumTraces:             1,
				NumChildSpans:         2,
				NumChildSpanVariation: 3,
			},
			wantErrMessage: "`span-variation` must be between 0 and `child-spans`-1 so that each trace has at least one child span",
		},
		{
			name: "Span variation equal to child spans",
			cfg: &Config{
				Config: config.Config{
					WorkerCount: 1,
				},
				NumTraces:             1,
				NumChildSpans:         2,
				NumChildSpanVariation: 2,
			},
			wantErrMessage: "`span-variation` must be between 0 and `child-spans`-1 so that each trace has at least one child span",
		},
		{
			name: "Error span percentage out of range",
			cfg: &Config{
				Config: config.Config{
					WorkerCount: 1,
				},
				NumTraces:           1,
				ErrorSpanPercentage: 101,
			},
			wantErrMessage: "`error-span-percentage` must be between 0 and 100",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			syncer := &mockSyncer{}

			tracerProvider := sdktrace.NewTracerProvider()
			sp := sdktrace.NewSimpleSpanProcessor(syncer)
			tracerProvider.RegisterSpanProcessor(sp)
			otel.SetTracerProvider(tracerProvider)
			logger, _ := zap.NewDevelopment()
			require.EqualError(t, run(tt.cfg, logger), tt.wantErrMessage)
		})
	}
}

var _ sdktrace.SpanExporter = (*mockSyncer)(nil)

type mockSyncer struct {
	spans []sdktrace.ReadOnlySpan
}

func (m *mockSyncer) ExportSpans(_ context.Context, spanData []sdktrace.ReadOnlySpan) error {
	m.spans = append(m.spans, spanData...)
	return nil
}

func (*mockSyncer) Shutdown(context.Context) error {
	panic("implement me")
}

func (m *mockSyncer) Reset() {
	m.spans = []sdktrace.ReadOnlySpan{}
}

func configWithNoAttributes(qty int, statusCode string) *Config {
	return &Config{
		Config: config.Config{
			WorkerCount:         1,
			TelemetryAttributes: nil,
		},
		NumTraces:  qty,
		StatusCode: statusCode,
	}
}

func configWithOneAttribute(qty int, statusCode string) *Config {
	return &Config{
		Config: config.Config{
			WorkerCount:         1,
			TelemetryAttributes: config.KeyValue{telemetryAttrKeyOne: telemetryAttrValueOne},
		},
		NumTraces:  qty,
		StatusCode: statusCode,
	}
}

func configWithMapAttribute(qty int, statusCode string) *Config {
	return &Config{
		Config: config.Config{
			WorkerCount: 1,
			TelemetryAttributes: config.KeyValue{
				"kubernetes": map[string]any{
					"namespace_name": "test-ns",
					"pod_name":       "test-pod",
					"labels":         map[string]any{"some_label": "test"},
				},
			},
		},
		NumTraces:  qty,
		StatusCode: statusCode,
	}
}

func expectedMapAttributeValue() attribute.Value {
	return attribute.MapValue(
		attribute.String("namespace_name", "test-ns"),
		attribute.String("pod_name", "test-pod"),
		attribute.Map("labels", attribute.String("some_label", "test")),
	)
}

func configWithMultipleAttributes(qty int, statusCode string) *Config {
	kvs := config.KeyValue{
		telemetryAttrKeyOne:     telemetryAttrValueOne,
		telemetryAttrKeyTwo:     telemetryAttrValueTwo,
		telemetryAttrIntKeyOne:  telemetryAttrIntValueOne,
		telemetryAttrBoolKeyOne: telemetryAttrBoolValueOne,
	}
	return &Config{
		Config: config.Config{
			WorkerCount:         1,
			TelemetryAttributes: kvs,
		},
		NumTraces:  qty,
		StatusCode: statusCode,
	}
}
