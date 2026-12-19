// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package logs

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	sdklog "go.opentelemetry.io/otel/sdk/log"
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

type mockExporter struct {
	logs        []sdklog.Record
	exportCalls [][]sdklog.Record // tracks each export call separately
}

func (m *mockExporter) Export(_ context.Context, records []sdklog.Record) error {
	m.logs = append(m.logs, records...)
	m.exportCalls = append(m.exportCalls, records)
	return nil
}

func (*mockExporter) Shutdown(context.Context) error {
	return nil
}

func (*mockExporter) ForceFlush(context.Context) error {
	return nil
}

func TestFixedNumberOfLogs(t *testing.T) {
	cfg := &Config{
		Config: config.Config{
			WorkerCount: 1,
		},
		NumLogs:        5,
		SeverityText:   "Info",
		SeverityNumber: 9,
	}

	m := &mockExporter{}
	expFunc := func() (sdklog.Exporter, error) {
		return m, nil
	}

	// test
	logger, _ := zap.NewDevelopment()
	require.NoError(t, run(cfg, expFunc, logger))

	time.Sleep(1 * time.Second)

	// verify
	require.Len(t, m.logs, 5)
}

func TestDurationInf(t *testing.T) {
	cfg := &Config{
		Config: config.Config{
			TotalDuration: types.DurationWithInf(-1),
		},
		SeverityText:   "Info",
		SeverityNumber: 9,
	}
	m := &mockExporter{}
	expFunc := func() (sdklog.Exporter, error) {
		return m, nil
	}

	// test
	require.NoError(t, run(cfg, expFunc, zap.NewNop()))
}

func TestRateOfLogs(t *testing.T) {
	cfg := &Config{
		Config: config.Config{
			Rate:          10,
			TotalDuration: types.DurationWithInf(time.Second / 2),
			WorkerCount:   1,
		},
		SeverityText:   "Info",
		SeverityNumber: 9,
	}
	m := &mockExporter{}
	expFunc := func() (sdklog.Exporter, error) {
		return m, nil
	}

	// test
	require.NoError(t, run(cfg, expFunc, zap.NewNop()))

	// verify
	// the minimum acceptable number of logs for the rate of 10/sec for half a second
	assert.GreaterOrEqual(t, len(m.logs), 5, "there should have been 5 or more logs, had %d", len(m.logs))
	// the maximum acceptable number of logs for the rate of 10/sec for half a second
	assert.LessOrEqual(t, len(m.logs), 20, "there should have been less than 20 logs, had %d", len(m.logs))
}

func TestUnthrottled(t *testing.T) {
	cfg := &Config{
		Config: config.Config{
			TotalDuration: types.DurationWithInf(1 * time.Second),
			WorkerCount:   1,
		},
		SeverityText:   "Info",
		SeverityNumber: 9,
	}
	m := &mockExporter{}
	expFunc := func() (sdklog.Exporter, error) {
		return m, nil
	}

	// test
	logger, _ := zap.NewDevelopment()
	require.NoError(t, run(cfg, expFunc, logger))

	assert.Greater(t, len(m.logs), 100, "there should have been more than 100 logs, had %d", len(m.logs))
}

func TestCustomBody(t *testing.T) {
	cfg := &Config{
		Body:    "custom body",
		NumLogs: 1,
		Config: config.Config{
			WorkerCount: 1,
		},
		SeverityText:   "Info",
		SeverityNumber: 9,
	}
	m := &mockExporter{}
	expFunc := func() (sdklog.Exporter, error) {
		return m, nil
	}

	// test
	logger, _ := zap.NewDevelopment()
	require.NoError(t, run(cfg, expFunc, logger))

	assert.Equal(t, "custom body", m.logs[0].Body().AsString())
}

func TestLogsWithNoTelemetryAttributes(t *testing.T) {
	cfg := configWithNoAttributes(2, "custom body")

	m := &mockExporter{}
	expFunc := func() (sdklog.Exporter, error) {
		return m, nil
	}

	// test
	logger, _ := zap.NewDevelopment()
	require.NoError(t, run(cfg, expFunc, logger))

	time.Sleep(1 * time.Second)

	// verify
	require.Len(t, m.logs, 2)
	for _, log := range m.logs {
		assert.Equal(t, 1, log.AttributesLen(), "shouldn't have more than 1 attribute")
	}
}

func TestLogsWithOneTelemetryAttributes(t *testing.T) {
	qty := 1
	cfg := configWithOneAttribute(qty, "custom body")

	m := &mockExporter{}
	expFunc := func() (sdklog.Exporter, error) {
		return m, nil
	}

	// test
	logger, _ := zap.NewDevelopment()
	require.NoError(t, run(cfg, expFunc, logger))

	time.Sleep(1 * time.Second)

	// verify
	require.Len(t, m.logs, qty)
	for _, l := range m.logs {
		assert.Equal(t, 2, l.AttributesLen(), "shouldn't have less than 2 attributes")

		l.WalkAttributes(func(attr attribute.KeyValue) bool {
			if attr.Key == telemetryAttrKeyOne {
				assert.Equal(t, telemetryAttrValueOne, attr.Value.AsString())
			}
			return true
		})
	}
}

func TestLogsWithMapTelemetryAttributes(t *testing.T) {
	qty := 1
	cfg := configWithMapAttribute(qty, "custom body")

	m := &mockExporter{}
	expFunc := func() (sdklog.Exporter, error) {
		return m, nil
	}

	// test
	logger, _ := zap.NewDevelopment()
	require.NoError(t, run(cfg, expFunc, logger))

	time.Sleep(1 * time.Second)

	// verify
	require.Len(t, m.logs, qty)
	for _, l := range m.logs {
		found := false
		l.WalkAttributes(func(attr attribute.KeyValue) bool {
			if attr.Key == "kubernetes" {
				found = true
				assert.Equal(t, expectedMapAttributeValue(), attr.Value)
			}
			return true
		})
		assert.True(t, found, "map attribute should be present")
	}
}

func TestLogsWithMultipleTelemetryAttributes(t *testing.T) {
	qty := 1
	cfg := configWithMultipleAttributes(qty, "custom body")

	m := &mockExporter{}
	expFunc := func() (sdklog.Exporter, error) {
		return m, nil
	}

	// test
	logger, _ := zap.NewDevelopment()
	require.NoError(t, run(cfg, expFunc, logger))

	time.Sleep(1 * time.Second)

	// verify
	require.Len(t, m.logs, qty)
	for _, l := range m.logs {
		assert.Equal(t, 5, l.AttributesLen(), "it must have multiple attributes here")
		l.WalkAttributes(func(attr attribute.KeyValue) bool {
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
			return true
		})
	}
}

func TestLogsWithTraceIDAndSpanID(t *testing.T) {
	qty := 1
	cfg := configWithOneAttribute(qty, "custom body")
	cfg.TraceID = "ae87dadd90e9935a4bc9660628efd569"
	cfg.SpanID = "5828fa4960140870"

	m := &mockExporter{}
	expFunc := func() (sdklog.Exporter, error) {
		return m, nil
	}

	// test
	logger, _ := zap.NewDevelopment()
	require.NoError(t, run(cfg, expFunc, logger))

	// verify
	require.Len(t, m.logs, qty)
	for _, l := range m.logs {
		assert.Equal(t, "ae87dadd90e9935a4bc9660628efd569", l.TraceID().String())
		assert.Equal(t, "5828fa4960140870", l.SpanID().String())
	}
}

func TestBatching(t *testing.T) {
	cfg := &Config{
		NumLogs:        5,
		SeverityText:   "Info",
		SeverityNumber: 9,
	}
	cfg.WorkerCount = 1
	cfg.Batch = true
	cfg.BatchSize = 3
	m := &mockExporter{}
	expFunc := func() (sdklog.Exporter, error) {
		return m, nil
	}

	// test
	logger, _ := zap.NewDevelopment()
	require.NoError(t, run(cfg, expFunc, logger))

	// verify that logs were batched correctly
	assert.Len(t, m.logs, 5, "should have received all 5 logs")

	// verify batching behavior: should have 2 export calls
	// First call: 3 logs (batch size reached)
	// Second call: 2 logs (remaining logs flushed at end)
	assert.Len(t, m.exportCalls, 2, "should have made 2 export calls")
	assert.Len(t, m.exportCalls[0], 3, "first batch should have 3 logs")
	assert.Len(t, m.exportCalls[1], 2, "second batch should have 2 logs")
}

func TestNoBatching(t *testing.T) {
	cfg := &Config{
		NumLogs:        5,
		SeverityText:   "Info",
		SeverityNumber: 9,
	}
	cfg.WorkerCount = 1
	cfg.Batch = false // batching disabled
	m := &mockExporter{}
	expFunc := func() (sdklog.Exporter, error) {
		return m, nil
	}

	// test
	logger, _ := zap.NewDevelopment()
	require.NoError(t, run(cfg, expFunc, logger))

	// verify that logs were sent immediately (no batching)
	assert.Len(t, m.logs, 5, "should have received all 5 logs")

	// verify no batching behavior: should have 5 export calls, each with 1 log
	assert.Len(t, m.exportCalls, 5, "should have made 5 export calls (one per log)")
	for i, call := range m.exportCalls {
		assert.Len(t, call, 1, "export call %d should have exactly 1 log", i)
	}
}

func TestValidate(t *testing.T) {
	tests := []struct {
		name           string
		cfg            *Config
		wantErrMessage string
	}{
		{
			name: "No duration, NumLogs",
			cfg: &Config{
				Config: config.Config{
					WorkerCount: 1,
				},
				TraceID: "123",
			},
			wantErrMessage: "either `logs` or `duration` must be greater than 0",
		},
		{
			name: "TraceID invalid",
			cfg: &Config{
				Config: config.Config{
					WorkerCount: 1,
				},
				NumLogs: 5,
				TraceID: "123",
			},
			wantErrMessage: "TraceID must be a 32 character hex string, like: 'ae87dadd90e9935a4bc9660628efd569'",
		},
		{
			name: "SpanID invalid",
			cfg: &Config{
				Config: config.Config{
					WorkerCount: 1,
				},
				NumLogs: 5,
				TraceID: "ae87dadd90e9935a4bc9660628efd569",
				SpanID:  "123",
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
				NumLogs: 5,
			},
			wantErrMessage: "load size must be non-negative, found -1",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := &mockExporter{}
			expFunc := func() (sdklog.Exporter, error) {
				return m, nil
			}
			logger, _ := zap.NewDevelopment()
			require.EqualError(t, run(tt.cfg, expFunc, logger), tt.wantErrMessage)
		})
	}
}

func configWithNoAttributes(qty int, body string) *Config {
	return &Config{
		Body:    body,
		NumLogs: qty,
		Config: config.Config{
			WorkerCount:         1,
			TelemetryAttributes: nil,
		},
		SeverityText:   "Info",
		SeverityNumber: 9,
	}
}

func configWithOneAttribute(qty int, body string) *Config {
	return &Config{
		Body:    body,
		NumLogs: qty,
		Config: config.Config{
			WorkerCount:         1,
			TelemetryAttributes: config.KeyValue{telemetryAttrKeyOne: telemetryAttrValueOne},
		},
		SeverityText:   "Info",
		SeverityNumber: 9,
	}
}

func configWithMapAttribute(qty int, body string) *Config {
	return &Config{
		Body:    body,
		NumLogs: qty,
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
		SeverityText:   "Info",
		SeverityNumber: 9,
	}
}

func expectedMapAttributeValue() attribute.Value {
	return attribute.MapValue(
		attribute.String("namespace_name", "test-ns"),
		attribute.String("pod_name", "test-pod"),
		attribute.Map("labels", attribute.String("some_label", "test")),
	)
}

func configWithMultipleAttributes(qty int, body string) *Config {
	kvs := config.KeyValue{
		telemetryAttrKeyOne:     telemetryAttrValueOne,
		telemetryAttrKeyTwo:     telemetryAttrValueTwo,
		telemetryAttrIntKeyOne:  telemetryAttrIntValueOne,
		telemetryAttrBoolKeyOne: telemetryAttrBoolValueOne,
	}
	return &Config{
		Body:    body,
		NumLogs: qty,
		Config: config.Config{
			WorkerCount:         1,
			TelemetryAttributes: kvs,
		},
		SeverityText:   "Info",
		SeverityNumber: 9,
	}
}

func TestLogsWithLoadSize(t *testing.T) {
	// arrange
	cfg := &Config{
		Config: config.Config{
			WorkerCount: 1,
			LoadSize:    2, // 2MB of load data
		},
		NumLogs:        1,
		Body:           "test log",
		SeverityText:   "Info",
		SeverityNumber: 9,
	}
	m := &mockExporter{}
	expFunc := func() (sdklog.Exporter, error) {
		return m, nil
	}

	// act
	logger, _ := zap.NewDevelopment()
	require.NoError(t, run(cfg, expFunc, logger))

	time.Sleep(1 * time.Second)

	// assert
	require.Len(t, m.logs, 1)
	logRecord := m.logs[0]

	// Should have 3 attributes: "app" + 2 load attributes (load-0 and load-1)
	assert.Equal(t, 3, logRecord.AttributesLen(), "should have 3 attributes")

	// Check that load attributes exist and have the expected size
	var load0Found, load1Found bool
	logRecord.WalkAttributes(func(attr attribute.KeyValue) bool {
		if attr.Key == "load-0" {
			load0Found = true
			assert.Len(t, attr.Value.AsString(), config.CharactersPerMB, "load-0 should have 1MB of data")
		}
		if attr.Key == "load-1" {
			load1Found = true
			assert.Len(t, attr.Value.AsString(), config.CharactersPerMB, "load-1 should have 1MB of data")
		}
		return true
	})

	assert.True(t, load0Found, "should have load-0 attribute")
	assert.True(t, load1Found, "should have load-1 attribute")
}

func TestLogsWithDefaultLoadSize(t *testing.T) {
	// arrange
	cfg := NewConfig()
	cfg.NumLogs = 1
	cfg.Body = "test log"
	// LoadSize should default to 0

	m := &mockExporter{}
	expFunc := func() (sdklog.Exporter, error) {
		return m, nil
	}

	// act
	logger, _ := zap.NewDevelopment()
	require.NoError(t, run(cfg, expFunc, logger))

	time.Sleep(1 * time.Second)

	// assert
	require.Len(t, m.logs, 1)
	logRecord := m.logs[0]

	// Should have only 1 attribute ("app") by default (LoadSize = 0)
	assert.Equal(t, 1, logRecord.AttributesLen(), "should have only 1 attribute by default")
}

func TestLogsReportZeroDroppedAttributes(t *testing.T) {
	for _, batch := range []bool{false, true} {
		t.Run(fmt.Sprintf("batch=%v", batch), func(t *testing.T) {
			cfg := configWithOneAttribute(1, "custom body")
			cfg.Batch = batch
			cfg.BatchSize = 10

			m := &mockExporter{}
			expFunc := func() (sdklog.Exporter, error) {
				return m, nil
			}

			require.NoError(t, run(cfg, expFunc, zap.NewNop()))

			require.Len(t, m.logs, 1)
			assert.Equal(t, 0, m.logs[0].DroppedAttributes(), "no attributes are dropped, so the count must be zero")
		})
	}
}

func TestLogsWithZeroLoadSize(t *testing.T) {
	// arrange
	cfg := &Config{
		Config: config.Config{
			WorkerCount: 1,
			LoadSize:    0, // Disable load size
		},
		NumLogs:        1,
		Body:           "test log",
		SeverityText:   "Info",
		SeverityNumber: 9,
	}
	m := &mockExporter{}
	expFunc := func() (sdklog.Exporter, error) {
		return m, nil
	}

	// act
	logger, _ := zap.NewDevelopment()
	require.NoError(t, run(cfg, expFunc, logger))

	time.Sleep(1 * time.Second)

	// assert
	require.Len(t, m.logs, 1)
	logRecord := m.logs[0]

	// Should have only 1 attribute ("app") when LoadSize is 0
	assert.Equal(t, 1, logRecord.AttributesLen(), "should have only 1 attribute when LoadSize is 0")
}

// syncExporter is safe to use from several goroutines and keeps a copy of
// every record, since the worker reuses its buffer after each export.
type syncExporter struct {
	mu         sync.Mutex
	logs       []sdklog.Record
	batchSizes []int
}

func (m *syncExporter) Export(_ context.Context, records []sdklog.Record) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range records {
		m.logs = append(m.logs, records[i].Clone())
	}
	m.batchSizes = append(m.batchSizes, len(records))
	return nil
}

func (*syncExporter) Shutdown(context.Context) error {
	return nil
}

func (*syncExporter) ForceFlush(context.Context) error {
	return nil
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
		SeverityText:   "Info",
		SeverityNumber: 9,
	}
	cfg.WorkerCount = 1
	cfg.Rate = 20
	cfg.TotalDuration = types.DurationWithInf(2 * time.Second)
	cfg.Batch = true
	cfg.BatchSize = 1000
	cfg.BatchTimeout = 100 * time.Millisecond
	m := &syncExporter{}

	done := make(chan error, 1)
	go func() {
		done <- run(cfg, func() (sdklog.Exporter, error) { return m, nil }, zap.NewNop())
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

// TestBatchTimeoutExportsEveryLog runs the timer flush against the size
// flush and the final flush and checks the number of exported logs.
func TestBatchTimeoutExportsEveryLog(t *testing.T) {
	const qty = 20000
	cfg := &Config{
		NumLogs:        qty,
		SeverityText:   "Info",
		SeverityNumber: 9,
	}
	cfg.WorkerCount = 4
	cfg.Batch = true
	cfg.BatchSize = 7
	cfg.BatchTimeout = time.Microsecond
	m := &syncExporter{}
	expFunc := func() (sdklog.Exporter, error) {
		return m, nil
	}

	require.NoError(t, run(cfg, expFunc, zap.NewNop()))

	m.mu.Lock()
	defer m.mu.Unlock()
	require.Len(t, m.logs, qty*cfg.WorkerCount, "every log should be exported once")
}

// TestBatchTimeoutTickAfterSizeSend replays this order of events: the flush
// timer fires, a full batch is sent before the timer handler gets the lock,
// one more log is queued, and only then the handler runs. The handler must
// not send that single log right away, because a batch was just sent.
func TestBatchTimeoutTickAfterSizeSend(t *testing.T) {
	m := &syncExporter{}
	w := &worker{
		batch:        true,
		batchSize:    2,
		batchTimeout: time.Hour,
		batchBuffer:  make([]sdklog.Record, 0),
		logger:       zap.NewNop(),
	}
	w.flushTimer = time.NewTimer(w.batchTimeout)
	defer w.flushTimer.Stop()
	w.flushDeadline = time.Now().Add(-time.Second) // the timer has fired

	var r sdklog.Record
	w.addToBuffer(r, m) // the producer wins the lock: full batch is sent
	w.addToBuffer(r, m)
	w.addToBuffer(r, m) // and one more log is queued

	w.bufferMutex.Lock()
	w.flushOnTimeout(m) // the handler for the tick that already fired
	w.bufferMutex.Unlock()

	assert.Equal(t, []int{2}, m.sizes(), "the tick must not send the new log right after a full batch")
	assert.Len(t, w.batchBuffer, 1)

	// Once the deadline passes, the timer sends the waiting log.
	w.flushDeadline = time.Now().Add(-time.Second)
	w.bufferMutex.Lock()
	w.flushOnTimeout(m)
	w.bufferMutex.Unlock()
	assert.Equal(t, []int{2, 1}, m.sizes())
	assert.Empty(t, w.batchBuffer)
}

func TestParseIDs(t *testing.T) {
	traceID, spanID, err := parseIDs(&Config{TraceID: "ae87dadd90e9935a4bc9660628efd569", SpanID: "5828fa4960140870"})
	require.NoError(t, err)
	assert.Equal(t, "ae87dadd90e9935a4bc9660628efd569", traceID.String())
	assert.Equal(t, "5828fa4960140870", spanID.String())

	traceID, spanID, err = parseIDs(&Config{})
	require.NoError(t, err)
	assert.False(t, traceID.IsValid())
	assert.False(t, spanID.IsValid())

	_, _, err = parseIDs(&Config{TraceID: "not hex"})
	require.ErrorContains(t, err, "invalid trace ID")
	_, _, err = parseIDs(&Config{SpanID: "not hex"})
	require.ErrorContains(t, err, "invalid span ID")
}
