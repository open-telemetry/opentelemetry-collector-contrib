// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package metrics

import (
	"context"
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/sdk/resource"
	"go.uber.org/zap"
	"golang.org/x/time/rate"

	"github.com/open-telemetry/opentelemetry-collector-contrib/cmd/telemetrygen/internal/config"
	types "github.com/open-telemetry/opentelemetry-collector-contrib/cmd/telemetrygen/pkg"
)

const (
	telemetryAttrKeyOne       = "key1"
	telemetryAttrKeyTwo       = "key2"
	telemetryAttrValueOne     = "value1"
	telemetryAttrValueTwo     = "value2"
	telemetryAttrIntKeyOne    = "intKey1"
	telemetryAttrIntValueOne  = 1
	telemetryAttrBoolKeyOne   = "boolKey1"
	telemetryAttrBoolValueOne = true
)

type mockExporter struct {
	rms         []*metricdata.ResourceMetrics
	exportTimes []time.Time
}

func (*mockExporter) Temporality(sdkmetric.InstrumentKind) metricdata.Temporality {
	return metricdata.DeltaTemporality
}

func (*mockExporter) Aggregation(sdkmetric.InstrumentKind) sdkmetric.Aggregation {
	return sdkmetric.AggregationDefault{}
}

func (m *mockExporter) Export(_ context.Context, metrics *metricdata.ResourceMetrics) error {
	m.rms = append(m.rms, metrics)
	m.exportTimes = append(m.exportTimes, time.Now())
	return nil
}

func (*mockExporter) ForceFlush(context.Context) error {
	return nil
}

func (mockExporter) Shutdown(context.Context) error {
	return nil
}

func checkMetricTemporality(t *testing.T, ms metricdata.Metrics, metricType MetricType, expectedAggregationTemporality metricdata.Temporality) {
	switch metricType {
	case MetricTypeSum:
		sumData, ok := ms.Data.(metricdata.Sum[int64])
		require.True(t, ok, "expected Sum data type")
		assert.Equal(t, expectedAggregationTemporality, sumData.Temporality)
	case MetricTypeHistogram:
		histogramData, ok := ms.Data.(metricdata.Histogram[int64])
		require.True(t, ok, "expected Histogram data type")
		assert.Equal(t, expectedAggregationTemporality, histogramData.Temporality)
	default:
		t.Fatalf("unsupported metric type: %v", metricType)
	}
}

func TestFixedNumberOfMetrics(t *testing.T) {
	// arrange
	cfg := &Config{
		Config: config.Config{
			WorkerCount: 1,
		},
		NumMetrics: 5,
		MetricType: MetricTypeSum,
	}
	m := &mockExporter{}
	expFunc := func() (sdkmetric.Exporter, error) {
		return m, nil
	}

	// act
	logger, _ := zap.NewDevelopment()
	require.NoError(t, run(cfg, expFunc, logger))
	time.Sleep(1 * time.Second)

	// assert
	require.Len(t, m.rms, 5)
}

func TestDurationInf(t *testing.T) {
	cfg := &Config{
		Config: config.Config{
			TotalDuration: types.DurationWithInf(-1),
		},
		MetricType: MetricTypeSum,
	}
	m := &mockExporter{}
	expFunc := func() (sdkmetric.Exporter, error) {
		return m, nil
	}

	// test
	require.NoError(t, run(cfg, expFunc, zap.NewNop()))
}

func TestRateOfMetrics(t *testing.T) {
	// The fake clock only advances while every goroutine is blocked, so a slow machine can't change the timing.
	synctest.Test(t, func(t *testing.T) {
		// arrange
		cfg := &Config{
			Config: config.Config{
				Rate:        10,
				WorkerCount: 1,
			},
			NumMetrics: 6,
			MetricType: MetricTypeSum,
		}
		m := &mockExporter{}
		expFunc := func() (sdkmetric.Exporter, error) {
			return m, nil
		}

		// act
		require.NoError(t, run(cfg, expFunc, zap.NewNop()))

		// assert
		require.Len(t, m.exportTimes, 6)
		for i := 1; i < len(m.exportTimes); i++ {
			assert.Equal(t, 100*time.Millisecond, m.exportTimes[i].Sub(m.exportTimes[i-1]), "time between exports %d and %d", i-1, i)
		}
	})
}

func TestMetricsStopAfterTotalDuration(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// arrange
		cfg := &Config{
			Config: config.Config{
				Rate:          10,
				TotalDuration: types.DurationWithInf(time.Second / 2),
				WorkerCount:   1,
			},
			MetricType: MetricTypeSum,
		}
		m := &mockExporter{}
		expFunc := func() (sdkmetric.Exporter, error) {
			return m, nil
		}
		start := time.Now()

		// act
		require.NoError(t, run(cfg, expFunc, zap.NewNop()))

		// assert
		require.NotEmpty(t, m.exportTimes)
		lastExport := m.exportTimes[len(m.exportTimes)-1].Sub(start)
		// Exports are 100ms apart, and one that is already waiting when the duration ends is still sent.
		assert.InDelta(t, time.Second/2, lastExport, float64(100*time.Millisecond))
	})
}

func TestMetricsWithTemporality(t *testing.T) {
	tests := []struct {
		name                           string
		metricType                     MetricType
		aggregationTemporality         AggregationTemporality
		expectedAggregationTemporality metricdata.Temporality
	}{
		{
			name:                           "Sum: delta temporality",
			metricType:                     MetricTypeSum,
			aggregationTemporality:         AggregationTemporality(metricdata.DeltaTemporality),
			expectedAggregationTemporality: metricdata.DeltaTemporality,
		},
		{
			name:                           "Sum: cumulative temporality",
			metricType:                     MetricTypeSum,
			aggregationTemporality:         AggregationTemporality(metricdata.CumulativeTemporality),
			expectedAggregationTemporality: metricdata.CumulativeTemporality,
		},
		{
			name:                           "Histogram: delta temporality",
			metricType:                     MetricTypeHistogram,
			aggregationTemporality:         AggregationTemporality(metricdata.DeltaTemporality),
			expectedAggregationTemporality: metricdata.DeltaTemporality,
		},
		{
			name:                           "Histogram: cumulative temporality",
			metricType:                     MetricTypeHistogram,
			aggregationTemporality:         AggregationTemporality(metricdata.CumulativeTemporality),
			expectedAggregationTemporality: metricdata.CumulativeTemporality,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// arrange
			cfg := &Config{
				Config: config.Config{
					WorkerCount: 1,
				},
				NumMetrics:             1,
				MetricName:             "test",
				MetricType:             tt.metricType,
				AggregationTemporality: tt.aggregationTemporality,
			}
			m := &mockExporter{}
			expFunc := func() (sdkmetric.Exporter, error) {
				return m, nil
			}

			// act
			logger, _ := zap.NewDevelopment()
			require.NoError(t, run(cfg, expFunc, logger))

			time.Sleep(1 * time.Second)

			// assert
			require.Len(t, m.rms, 1)
			ms := m.rms[0].ScopeMetrics[0].Metrics[0]
			assert.Equal(t, "test", ms.Name)

			checkMetricTemporality(t, ms, tt.metricType, tt.expectedAggregationTemporality)
		})
	}
}

func TestUnthrottled(t *testing.T) {
	// arrange
	cfg := &Config{
		Config: config.Config{
			TotalDuration: types.DurationWithInf(1 * time.Second),
			WorkerCount:   1,
		},
		MetricType: MetricTypeSum,
	}
	m := &mockExporter{}
	expFunc := func() (sdkmetric.Exporter, error) {
		return m, nil
	}

	// act
	logger, _ := zap.NewDevelopment()
	require.NoError(t, run(cfg, expFunc, logger))

	// assert
	assert.Greater(t, len(m.rms), 100, "there should have been more than 100 metrics, had %d", len(m.rms))
}

func TestSumNoTelemetryAttrs(t *testing.T) {
	// arrange
	qty := 2
	cfg := configWithNoAttributes(MetricTypeSum, qty)
	m := &mockExporter{}
	expFunc := func() (sdkmetric.Exporter, error) {
		return m, nil
	}

	// act
	logger, _ := zap.NewDevelopment()
	require.NoError(t, run(cfg, expFunc, logger))

	time.Sleep(1 * time.Second)

	// asserts
	require.Len(t, m.rms, qty)

	rms := m.rms
	for i := range qty {
		ms := rms[i].ScopeMetrics[0].Metrics[0]
		assert.Equal(t, "test", ms.Name)
		// @note update when telemetrygen allow other metric types
		attr := ms.Data.(metricdata.Sum[int64]).DataPoints[0].Attributes
		assert.Equal(t, 0, attr.Len(), "it shouldn't have attrs here")
	}
}

func TestGaugeNoTelemetryAttrs(t *testing.T) {
	// arrange
	qty := 2
	cfg := configWithNoAttributes(MetricTypeGauge, qty)
	m := &mockExporter{}
	expFunc := func() (sdkmetric.Exporter, error) {
		return m, nil
	}

	// act
	logger, _ := zap.NewDevelopment()
	require.NoError(t, run(cfg, expFunc, logger))

	time.Sleep(1 * time.Second)

	// asserts
	require.Len(t, m.rms, qty)

	rms := m.rms
	for i := range qty {
		ms := rms[i].ScopeMetrics[0].Metrics[0]
		assert.Equal(t, "test", ms.Name)
		// @note update when telemetrygen allow other metric types
		attr := ms.Data.(metricdata.Gauge[int64]).DataPoints[0].Attributes
		assert.Equal(t, 0, attr.Len(), "it shouldn't have attrs here")
	}
}

func TestSumSingleTelemetryAttr(t *testing.T) {
	// arrange
	qty := 2
	cfg := configWithOneAttribute(MetricTypeSum, qty)
	m := &mockExporter{}
	expFunc := func() (sdkmetric.Exporter, error) {
		return m, nil
	}

	// act
	logger, _ := zap.NewDevelopment()
	require.NoError(t, run(cfg, expFunc, logger))

	time.Sleep(1 * time.Second)

	// asserts
	require.Len(t, m.rms, qty)

	rms := m.rms
	for i := range qty {
		ms := rms[i].ScopeMetrics[0].Metrics[0]
		assert.Equal(t, "test", ms.Name)
		// @note update when telemetrygen allow other metric types
		attr := ms.Data.(metricdata.Sum[int64]).DataPoints[0].Attributes
		assert.Equal(t, 1, attr.Len(), "it must have a single attribute here")
		actualValue, _ := attr.Value(telemetryAttrKeyOne)
		assert.Equal(t, telemetryAttrValueOne, actualValue.AsString(), "it should be "+telemetryAttrValueOne)
	}
}

func TestSumMapTelemetryAttr(t *testing.T) {
	// arrange
	qty := 2
	cfg := configWithMapAttribute(MetricTypeSum, qty)
	m := &mockExporter{}
	expFunc := func() (sdkmetric.Exporter, error) {
		return m, nil
	}

	// act
	logger, _ := zap.NewDevelopment()
	require.NoError(t, run(cfg, expFunc, logger))

	time.Sleep(1 * time.Second)

	// asserts
	require.Len(t, m.rms, qty)

	for i := range qty {
		ms := m.rms[i].ScopeMetrics[0].Metrics[0]
		attr := ms.Data.(metricdata.Sum[int64]).DataPoints[0].Attributes
		actualValue, found := attr.Value("kubernetes")
		require.True(t, found, "map attribute should be present")
		assert.Equal(t, expectedMapAttributeValue(), actualValue)
	}
}

func TestGaugeSingleTelemetryAttr(t *testing.T) {
	// arrange
	qty := 2
	cfg := configWithOneAttribute(MetricTypeGauge, qty)
	m := &mockExporter{}
	expFunc := func() (sdkmetric.Exporter, error) {
		return m, nil
	}

	// act
	logger, _ := zap.NewDevelopment()
	require.NoError(t, run(cfg, expFunc, logger))

	time.Sleep(1 * time.Second)

	// asserts
	require.Len(t, m.rms, qty)

	rms := m.rms
	for i := range qty {
		ms := rms[i].ScopeMetrics[0].Metrics[0]
		assert.Equal(t, "test", ms.Name)
		// @note update when telemetrygen allow other metric types
		attr := ms.Data.(metricdata.Gauge[int64]).DataPoints[0].Attributes
		assert.Equal(t, 1, attr.Len(), "it must have a single attribute here")
		actualValue, _ := attr.Value(telemetryAttrKeyOne)
		assert.Equal(t, telemetryAttrValueOne, actualValue.AsString(), "it should be "+telemetryAttrValueOne)
	}
}

func TestSumMultipleTelemetryAttr(t *testing.T) {
	// arrange
	qty := 2
	cfg := configWithMultipleAttributes(MetricTypeSum, qty)
	m := &mockExporter{}
	expFunc := func() (sdkmetric.Exporter, error) {
		return m, nil
	}

	// act
	logger, _ := zap.NewDevelopment()
	require.NoError(t, run(cfg, expFunc, logger))

	time.Sleep(1 * time.Second)

	// asserts
	require.Len(t, m.rms, qty)

	rms := m.rms
	var actualValue attribute.Value
	for i := range qty {
		ms := rms[i].ScopeMetrics[0].Metrics[0]
		// @note update when telemetrygen allow other metric types
		attr := ms.Data.(metricdata.Sum[int64]).DataPoints[0].Attributes
		assert.Equal(t, 4, attr.Len(), "it must have multiple attributes here")
		actualValue, _ = attr.Value(telemetryAttrKeyOne)
		assert.Equal(t, telemetryAttrValueOne, actualValue.AsString(), "it should be %s", telemetryAttrValueOne)
		actualValue, _ = attr.Value(telemetryAttrKeyTwo)
		assert.Equal(t, telemetryAttrValueTwo, actualValue.AsString(), "it should be %s", telemetryAttrValueTwo)
		actualValue, _ = attr.Value(telemetryAttrIntKeyOne)
		assert.Equal(t, int64(telemetryAttrIntValueOne), actualValue.AsInt64(), "it should be %d", telemetryAttrIntValueOne)
		actualValue, _ = attr.Value(telemetryAttrBoolKeyOne)
		assert.Equal(t, telemetryAttrBoolValueOne, actualValue.AsBool(), "it should be %t", telemetryAttrBoolValueOne)
	}
}

func TestGaugeMultipleTelemetryAttr(t *testing.T) {
	// arrange
	qty := 2
	cfg := configWithMultipleAttributes(MetricTypeGauge, qty)
	m := &mockExporter{}
	expFunc := func() (sdkmetric.Exporter, error) {
		return m, nil
	}

	// act
	logger, _ := zap.NewDevelopment()
	require.NoError(t, run(cfg, expFunc, logger))

	time.Sleep(1 * time.Second)

	// asserts
	require.Len(t, m.rms, qty)

	rms := m.rms
	var actualValue attribute.Value
	for i := range qty {
		ms := rms[i].ScopeMetrics[0].Metrics[0]
		// @note update when telemetrygen allow other metric types
		attr := ms.Data.(metricdata.Gauge[int64]).DataPoints[0].Attributes
		assert.Equal(t, 4, attr.Len(), "it must have multiple attributes here")
		actualValue, _ = attr.Value(telemetryAttrKeyOne)
		assert.Equal(t, telemetryAttrValueOne, actualValue.AsString(), "it should be "+telemetryAttrValueOne)
		actualValue, _ = attr.Value(telemetryAttrKeyTwo)
		assert.Equal(t, telemetryAttrValueTwo, actualValue.AsString(), "it should be "+telemetryAttrValueTwo)
		actualValue, _ = attr.Value(telemetryAttrIntKeyOne)
		assert.Equal(t, int64(telemetryAttrIntValueOne), actualValue.AsInt64(), "it should be %d", telemetryAttrIntValueOne)
		actualValue, _ = attr.Value(telemetryAttrBoolKeyOne)
		assert.Equal(t, telemetryAttrBoolValueOne, actualValue.AsBool(), "it should be %t", telemetryAttrBoolValueOne)
	}
}

func TestValidate(t *testing.T) {
	tests := []struct {
		name           string
		cfg            *Config
		wantErrMessage string
	}{
		{
			name: "No duration, NumMetrics, or Continuous",
			cfg: &Config{
				Config: config.Config{
					WorkerCount: 1,
				},
				MetricType: MetricTypeSum,
				TraceID:    "123",
			},
			wantErrMessage: "either `metrics` or `duration` must be greater than 0",
		},
		{
			name: "TraceID invalid",
			cfg: &Config{
				Config: config.Config{
					WorkerCount: 1,
				},
				NumMetrics: 5,
				MetricType: MetricTypeSum,
				TraceID:    "123",
			},
			wantErrMessage: "TraceID must be a 32 character hex string, like: 'ae87dadd90e9935a4bc9660628efd569'",
		},
		{
			name: "SpanID invalid",
			cfg: &Config{
				Config: config.Config{
					WorkerCount: 1,
				},
				NumMetrics: 5,
				MetricType: MetricTypeSum,
				TraceID:    "ae87dadd90e9935a4bc9660628efd569",
				SpanID:     "123",
			},
			wantErrMessage: "SpanID must be a 16 character hex string, like: '5828fa4960140870'",
		},
		{
			name: "LoadSize negative",
			cfg: &Config{
				Config: config.Config{
					WorkerCount: 1,
					LoadSize:    -1,
				},
				NumMetrics: 5,
				MetricType: MetricTypeSum,
			},
			wantErrMessage: "load size must be non-negative, found -1",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := &mockExporter{}
			expFunc := func() (sdkmetric.Exporter, error) {
				return m, nil
			}
			logger, _ := zap.NewDevelopment()
			require.EqualError(t, run(tt.cfg, expFunc, logger), tt.wantErrMessage)
		})
	}
}

func configWithNoAttributes(metric MetricType, qty int) *Config {
	return &Config{
		Config: config.Config{
			WorkerCount:         1,
			TelemetryAttributes: nil,
		},
		NumMetrics: qty,
		MetricName: "test",
		MetricType: metric,
	}
}

func configWithOneAttribute(metric MetricType, qty int) *Config {
	return &Config{
		Config: config.Config{
			WorkerCount:         1,
			TelemetryAttributes: config.KeyValue{telemetryAttrKeyOne: telemetryAttrValueOne},
		},
		NumMetrics: qty,
		MetricName: "test",
		MetricType: metric,
	}
}

func configWithMapAttribute(metric MetricType, qty int) *Config {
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
		NumMetrics: qty,
		MetricName: "test",
		MetricType: metric,
	}
}

func expectedMapAttributeValue() attribute.Value {
	return attribute.MapValue(
		attribute.String("namespace_name", "test-ns"),
		attribute.String("pod_name", "test-pod"),
		attribute.Map("labels", attribute.String("some_label", "test")),
	)
}

func configWithMultipleAttributes(metric MetricType, qty int) *Config {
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
		NumMetrics: qty,
		MetricType: metric,
	}
}

func configWithEnabledUnique(metric MetricType, qty int) *Config {
	return &Config{
		Config: config.Config{
			WorkerCount:         1,
			TelemetryAttributes: nil,
		},
		EnforceUniqueTimeseries: true,
		NumMetrics:              qty,
		MetricName:              "test",
		MetricType:              metric,
	}
}

func TestTemporalityStartTimes(t *testing.T) {
	tests := []struct {
		name        string
		temporality AggregationTemporality
		checkTimes  func(t *testing.T, firstTime, secondTime time.Time)
	}{
		{
			name:        "Cumulative temporality keeps same start timestamp",
			temporality: AggregationTemporality(metricdata.CumulativeTemporality),
			checkTimes: func(t *testing.T, firstTime, secondTime time.Time) {
				if !assert.Equal(t, firstTime, secondTime,
					"cumulative metrics should have same start time") {
					logTimestampDiff(t, firstTime, secondTime)
				}
			},
		},
		{
			name:        "Delta temporality has different start timestamps",
			temporality: AggregationTemporality(metricdata.DeltaTemporality),
			checkTimes: func(t *testing.T, firstTime, secondTime time.Time) {
				if !assert.True(t, secondTime.After(firstTime),
					"delta metrics should have increasing start times") {
					logTimestampDiff(t, firstTime, secondTime)
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := &mockExporter{}
			clock := &mockClock{
				now: time.Now(),
			}

			running := &atomic.Bool{}
			running.Store(true)

			wg := &sync.WaitGroup{}
			wg.Add(1)

			w := worker{
				metricName:             "test_metric",
				metricType:             MetricTypeSum,
				aggregationTemporality: tt.temporality,
				numMetrics:             2,
				running:                running,
				limitPerSecond:         rate.Inf,
				logger:                 zap.NewNop(),
				wg:                     wg,
				clock:                  clock,
			}

			w.simulateMetrics(resource.Default(), m, nil, nil)

			wg.Wait()

			require.GreaterOrEqual(t, len(m.rms), 2, "should have at least 2 metric points")

			firstMetric := m.rms[0].ScopeMetrics[0].Metrics[0]
			secondMetric := m.rms[1].ScopeMetrics[0].Metrics[0]

			firstStartTime := firstMetric.Data.(metricdata.Sum[int64]).DataPoints[0].StartTime
			secondStartTime := secondMetric.Data.(metricdata.Sum[int64]).DataPoints[0].StartTime

			tt.checkTimes(t, firstStartTime, secondStartTime)
		})
	}
}

func logTimestampDiff(t *testing.T, firstTime, secondTime time.Time) {
	t.Logf("Timestamp debug logging:\n"+
		"First start time:  %s\n"+
		"Second start time: %s\n"+
		"Difference: %v",
		firstTime.String(),
		secondTime.String(),
		secondTime.Sub(firstTime))
}

func TestUniqueSumTimeseries(t *testing.T) {
	// arrange
	qty := 4
	cfg := configWithEnabledUnique(MetricTypeSum, qty)
	m := &mockExporter{}
	expFunc := func() (sdkmetric.Exporter, error) {
		return m, nil
	}

	// act
	logger, _ := zap.NewDevelopment()
	require.NoError(t, run(cfg, expFunc, logger))

	time.Sleep(1 * time.Second)

	// asserts
	require.Len(t, m.rms, qty)

	rms := m.rms
	var actualValue attribute.Value
	var exist bool
	for i := range qty {
		ms := rms[i].ScopeMetrics[0].Metrics[0]
		// @note update when telemetrygen allow other metric types
		attr := ms.Data.(metricdata.Sum[int64]).DataPoints[0].Attributes
		assert.Equal(t, 1, attr.Len(), "it must have one attribute here")
		actualValue, exist = attr.Value(timeBoxAttributeName)
		assert.True(t, exist, "it should have the timebox attribute")
		assert.LessOrEqual(t, actualValue.AsInt64(), int64(4), "it should be between 0 and 4")
	}
}

func TestUniqueTimeseriesAttributesAreIterationLocal(t *testing.T) {
	metricTypes := []MetricType{
		MetricTypeGauge,
		MetricTypeSum,
		MetricTypeHistogram,
		MetricTypeExponentialHistogram,
	}

	for _, metricType := range metricTypes {
		t.Run(string(metricType), func(t *testing.T) {
			const qty = 4

			// Leave spare capacity after the base attribute so the original
			// implementation's repeated append mutates observable backing storage.
			backingAttrs := make([]attribute.KeyValue, qty+1)
			backingAttrs[0] = attribute.String(telemetryAttrKeyOne, telemetryAttrValueOne)
			for i := 1; i < len(backingAttrs); i++ {
				backingAttrs[i] = attribute.Int("sentinel", i)
			}
			expectedBackingAttrs := append([]attribute.KeyValue(nil), backingAttrs...)
			signalAttrs := backingAttrs[:1]

			m := &mockExporter{}
			running := &atomic.Bool{}
			running.Store(true)
			wg := &sync.WaitGroup{}
			wg.Add(1)
			w := worker{
				metricName:     "test_metric",
				metricType:     metricType,
				numMetrics:     qty,
				enforceUnique:  true,
				running:        running,
				limitPerSecond: rate.Inf,
				logger:         zap.NewNop(),
				wg:             wg,
				clock:          &realClock{},
				rand:           rand.New(rand.NewPCG(1, 2)),
			}
			tb := &timeBox{
				enforceUnique: true,
				mutex:         &sync.Mutex{},
			}

			w.simulateMetrics(resource.Default(), m, signalAttrs, tb)
			wg.Wait()

			require.Len(t, m.rms, qty)
			assert.Equal(t, expectedBackingAttrs, backingAttrs, "signalAttrs backing storage must not be mutated")

			seenTimeboxes := make(map[int64]struct{}, qty)
			for _, rm := range m.rms {
				ms := rm.ScopeMetrics[0].Metrics[0]
				var attrs attribute.Set
				switch data := ms.Data.(type) {
				case metricdata.Gauge[int64]:
					attrs = data.DataPoints[0].Attributes
				case metricdata.Sum[int64]:
					attrs = data.DataPoints[0].Attributes
				case metricdata.Histogram[int64]:
					attrs = data.DataPoints[0].Attributes
				case metricdata.ExponentialHistogram[int64]:
					attrs = data.DataPoints[0].Attributes
				default:
					t.Fatalf("unsupported metric data type %T", ms.Data)
				}

				require.Equal(t, 2, attrs.Len())
				baseValue, exists := attrs.Value(telemetryAttrKeyOne)
				require.True(t, exists)
				assert.Equal(t, telemetryAttrValueOne, baseValue.AsString())
				timeboxValue, exists := attrs.Value(timeBoxAttributeName)
				require.True(t, exists)
				seenTimeboxes[timeboxValue.AsInt64()] = struct{}{}
			}
			assert.Len(t, seenTimeboxes, qty, "each data point should have a distinct timebox attribute")
		})
	}
}

// TestBatching tests the basic batching functionality
func TestBatching(t *testing.T) {
	mockExp := &mockExporter{}
	w := &worker{
		batchSize:    3,
		metricBuffer: make([]metricdata.ResourceMetrics, 0),
		bufferMutex:  sync.Mutex{},
		logger:       zap.NewNop(),
	}

	metric1 := metricdata.ResourceMetrics{ScopeMetrics: []metricdata.ScopeMetrics{{Metrics: []metricdata.Metrics{{Name: "test1"}}}}}
	metric2 := metricdata.ResourceMetrics{ScopeMetrics: []metricdata.ScopeMetrics{{Metrics: []metricdata.Metrics{{Name: "test2"}}}}}
	metric3 := metricdata.ResourceMetrics{ScopeMetrics: []metricdata.ScopeMetrics{{Metrics: []metricdata.Metrics{{Name: "test3"}}}}}

	w.addToBuffer(metric1, mockExp)
	w.addToBuffer(metric2, mockExp)

	assert.Empty(t, mockExp.rms, "Should not export until batch size reached")
	assert.Len(t, w.metricBuffer, 2, "Should have 2 metrics in buffer")

	w.addToBuffer(metric3, mockExp)

	assert.Len(t, mockExp.rms, 1, "Should have exported 1 batch")
	assert.Empty(t, w.metricBuffer, "Buffer should be cleared after export")
}

// TestBatchSizeOne tests that batch size 1 works like direct export
func TestBatchSizeOne(t *testing.T) {
	mockExp := &mockExporter{}
	w := &worker{
		batchSize:    1,
		metricBuffer: make([]metricdata.ResourceMetrics, 0),
		bufferMutex:  sync.Mutex{},
		logger:       zap.NewNop(),
	}

	metric1 := metricdata.ResourceMetrics{ScopeMetrics: []metricdata.ScopeMetrics{{Metrics: []metricdata.Metrics{{Name: "test1"}}}}}
	metric2 := metricdata.ResourceMetrics{ScopeMetrics: []metricdata.ScopeMetrics{{Metrics: []metricdata.Metrics{{Name: "test2"}}}}}

	w.addToBuffer(metric1, mockExp)
	w.addToBuffer(metric2, mockExp)

	assert.Len(t, mockExp.rms, 2, "Should export each metric individually with batch size 1")
	assert.Empty(t, w.metricBuffer, "Buffer should be empty after each export")
}

func TestMetricsWithLoadSize(t *testing.T) {
	// arrange
	cfg := &Config{
		Config: config.Config{
			WorkerCount: 1,
			LoadSize:    2, // 2MB of load data
		},
		NumMetrics: 1,
		MetricName: "test",
		MetricType: MetricTypeSum,
	}
	m := &mockExporter{}
	expFunc := func() (sdkmetric.Exporter, error) {
		return m, nil
	}

	// act
	logger, _ := zap.NewDevelopment()
	require.NoError(t, run(cfg, expFunc, logger))

	time.Sleep(1 * time.Second)

	// assert
	require.Len(t, m.rms, 1)
	ms := m.rms[0].ScopeMetrics[0].Metrics[0]
	attr := ms.Data.(metricdata.Sum[int64]).DataPoints[0].Attributes

	// Should have 2 load attributes (load-0 and load-1) each with 1MB of data
	assert.Equal(t, 2, attr.Len(), "should have 2 load attributes")

	// Check that load attributes exist and have the expected size
	load0Value, exists := attr.Value("load-0")
	assert.True(t, exists, "should have load-0 attribute")
	assert.Len(t, load0Value.AsString(), config.CharactersPerMB, "load-0 should have 1MB of data")

	load1Value, exists := attr.Value("load-1")
	assert.True(t, exists, "should have load-1 attribute")
	assert.Len(t, load1Value.AsString(), config.CharactersPerMB, "load-1 should have 1MB of data")
}

func TestMetricsWithDefaultLoadSize(t *testing.T) {
	// arrange
	cfg := NewConfig()
	cfg.NumMetrics = 1
	cfg.MetricName = "test"
	cfg.MetricType = MetricTypeSum
	// LoadSize should default to 0

	m := &mockExporter{}
	expFunc := func() (sdkmetric.Exporter, error) {
		return m, nil
	}

	// act
	logger, _ := zap.NewDevelopment()
	require.NoError(t, run(cfg, expFunc, logger))

	time.Sleep(1 * time.Second)

	// assert
	require.Len(t, m.rms, 1)
	ms := m.rms[0].ScopeMetrics[0].Metrics[0]
	attr := ms.Data.(metricdata.Sum[int64]).DataPoints[0].Attributes

	// Should have no load attributes by default (LoadSize = 0)
	assert.Equal(t, 0, attr.Len(), "should have no load attributes by default")
}

// TestExponentialHistogramMetricGeneration tests ExponentialHistogram metric generation
func TestExponentialHistogramMetricGeneration(t *testing.T) {
	// arrange
	m := &mockExporter{}
	cfg := Config{
		Config: config.Config{
			WorkerCount: 1,
		},
		NumMetrics: 1,
		MetricName: "test_exp_hist",
		MetricType: MetricTypeExponentialHistogram,
	}
	logger := zap.NewNop()

	// act
	expFunc := func() (sdkmetric.Exporter, error) {
		return m, nil
	}
	require.NoError(t, run(&cfg, expFunc, logger))

	time.Sleep(100 * time.Millisecond)

	// assert
	require.Len(t, m.rms, 1)
	ms := m.rms[0].ScopeMetrics[0].Metrics[0]

	// Verify it's an ExponentialHistogram
	expHist, ok := ms.Data.(metricdata.ExponentialHistogram[int64])
	require.True(t, ok, "Expected ExponentialHistogram metric type")

	// Verify data point structure
	require.Len(t, expHist.DataPoints, 1)
	dp := expHist.DataPoints[0]
	assert.Equal(t, "test_exp_hist", ms.Name)
	assert.Positive(t, dp.Count)
	assert.Positive(t, dp.Sum)
	assert.Equal(t, 0.0, dp.ZeroThreshold)

	// Verify buckets exist
	assert.NotNil(t, dp.PositiveBucket)
	assert.NotNil(t, dp.NegativeBucket)
}

// syncExporter is a mockExporter that is safe to use from several goroutines
// and counts how many metrics each export call carried.
type syncExporter struct {
	mockExporter
	mu         sync.Mutex
	batchSizes []int
}

func (m *syncExporter) Export(ctx context.Context, rm *metricdata.ResourceMetrics) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.batchSizes = append(m.batchSizes, len(rm.ScopeMetrics))
	return m.mockExporter.Export(ctx, rm)
}

func (m *syncExporter) sizes() []int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]int(nil), m.batchSizes...)
}

// TestBatchTimeoutFlushesPartialBatch checks that a batch that never fills up
// is still sent once the batch timeout passes, instead of only when the run ends.
func TestBatchTimeoutFlushesPartialBatch(t *testing.T) {
	cfg := &Config{
		Config: config.Config{
			WorkerCount:   1,
			Rate:          20,
			TotalDuration: types.DurationWithInf(2 * time.Second),
			Batch:         true,
			BatchSize:     1000,
			BatchTimeout:  100 * time.Millisecond,
		},
		MetricType: MetricTypeSum,
	}
	m := &syncExporter{}

	done := make(chan error, 1)
	go func() {
		done <- run(cfg, func() (sdkmetric.Exporter, error) { return m, nil }, zap.NewNop())
	}()

	// The run lasts 2s and the batch can't fill up, so anything exported
	// before the run ends was sent by the timeout.
	assert.Eventually(t, func() bool { return len(m.sizes()) > 0 }, time.Second, 10*time.Millisecond,
		"a partial batch should be exported after the batch timeout, before the run ends")
	require.NoError(t, <-done)

	sizes := m.sizes()
	assert.Greater(t, len(sizes), 5, "expected several timeout flushes during a 2s run")
	for _, s := range sizes {
		assert.Less(t, s, cfg.BatchSize)
	}
}

// TestBatchTimeoutNoLossOrDuplicates runs the timer flush against the size
// flush and the final flush and checks every metric is exported exactly once.
func TestBatchTimeoutNoLossOrDuplicates(t *testing.T) {
	const qty = 20000
	cfg := &Config{
		Config: config.Config{
			WorkerCount:  4,
			Batch:        true,
			BatchSize:    7,
			BatchTimeout: time.Microsecond,
		},
		NumMetrics: qty,
		MetricType: MetricTypeGauge,
	}
	exporters := make([]*syncExporter, 0, cfg.WorkerCount)
	var mu sync.Mutex
	expFunc := func() (sdkmetric.Exporter, error) {
		mu.Lock()
		defer mu.Unlock()
		e := &syncExporter{}
		exporters = append(exporters, e)
		return e, nil
	}

	require.NoError(t, run(cfg, expFunc, zap.NewNop()))

	for _, e := range exporters {
		e.mu.Lock()
		values := make(map[int64]int, qty)
		for _, rm := range e.rms {
			for _, sm := range rm.ScopeMetrics {
				for _, dp := range sm.Metrics[0].Data.(metricdata.Gauge[int64]).DataPoints {
					values[dp.Value]++
				}
			}
		}
		e.mu.Unlock()
		require.Len(t, values, qty, "every metric should be exported")
		for v, n := range values {
			require.Equal(t, 1, n, "metric %d exported more than once", v)
		}
	}
}

// TestBatchTimeoutTickAfterSizeSend replays this order of events: the flush
// timer fires, a full batch is sent before the timer handler gets the lock,
// one more metric is queued, and only then the handler runs. The handler must
// not send that single metric right away, because a batch was just sent.
func TestBatchTimeoutTickAfterSizeSend(t *testing.T) {
	m := &syncExporter{}
	w := &worker{
		batch:        true,
		batchSize:    2,
		batchTimeout: time.Hour,
		metricBuffer: make([]metricdata.ResourceMetrics, 0),
		logger:       zap.NewNop(),
	}
	w.flushTimer = time.NewTimer(w.batchTimeout)
	defer w.flushTimer.Stop()
	w.flushDeadline = time.Now().Add(-time.Second) // the timer has fired

	rm := func(name string) metricdata.ResourceMetrics {
		return metricdata.ResourceMetrics{ScopeMetrics: []metricdata.ScopeMetrics{{Metrics: []metricdata.Metrics{{Name: name}}}}}
	}
	w.addToBuffer(rm("a"), m) // the producer wins the lock: full batch is sent
	w.addToBuffer(rm("b"), m)
	w.addToBuffer(rm("c"), m) // and one more metric is queued

	w.bufferMutex.Lock()
	w.flushOnTimeout(m) // the handler for the tick that already fired
	w.bufferMutex.Unlock()

	assert.Equal(t, []int{2}, m.sizes(), "the tick must not send the new metric right after a full batch")
	assert.Len(t, w.metricBuffer, 1)

	// Once the deadline passes, the timer sends the waiting metric.
	w.flushDeadline = time.Now().Add(-time.Second)
	w.bufferMutex.Lock()
	w.flushOnTimeout(m)
	w.bufferMutex.Unlock()
	assert.Equal(t, []int{2, 1}, m.sizes())
	assert.Empty(t, w.metricBuffer)
}
