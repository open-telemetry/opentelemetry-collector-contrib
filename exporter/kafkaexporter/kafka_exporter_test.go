// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package kafkaexporter

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kfake"
	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/kmsg"
	"go.opentelemetry.io/collector/client"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componentstatus"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/config/configoptional"
	"go.opentelemetry.io/collector/consumer/consumererror"
	"go.opentelemetry.io/collector/exporter"
	"go.opentelemetry.io/collector/exporter/exporterhelper"
	"go.opentelemetry.io/collector/exporter/exportertest"
	"go.opentelemetry.io/collector/exporter/xexporter"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/pprofile"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/collector/pdata/testdata"
	"go.opentelemetry.io/collector/pipeline"
	"go.opentelemetry.io/collector/pipeline/xpipeline"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/kafkaexporter/internal/kafkaclient"
	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/kafkaexporter/internal/metadata"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/kafka"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/kafka/kafkatest"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/kafka/configkafka"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/kafka/topic"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/pdatatest/plogtest"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/pdatatest/pmetrictest"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/pdatatest/ptracetest"
)

func TestTracesPusher_attr_Kgo(t *testing.T) {
	config := createDefaultConfig().(*Config)
	attributeKey := "my_custom_topic_key_traces"
	expectedTopicFromAttribute := "topic_from_traces_attr_kgo"
	config.TopicFromAttribute = attributeKey

	exp, fakeCluster := newKgoMockTracesExporter(t, *config,
		componenttest.NewNopHost(), expectedTopicFromAttribute,
	)

	traces := testdata.GenerateTraces(1)
	traces.ResourceSpans().At(0).Resource().Attributes().PutStr(attributeKey, expectedTopicFromAttribute)

	err := exp.exportData(t.Context(), traces)
	require.NoError(t, err)

	records := fetchKgoRecords(t,
		fakeCluster.ListenAddrs(), expectedTopicFromAttribute, 1,
	)
	fakeCluster.Close()

	require.Len(t, records, 1, "expected one message to be produced, got %d", len(records))
	record := records[0]
	assert.Equal(t, expectedTopicFromAttribute, record.Topic, "message topic mismatch")

	assert.NotEmpty(t, record.Value)
	assert.Empty(t, record.Headers, "expected no headers for this test case")
	assert.Nil(t, record.Key, "expected nil key for this test case")
}

func TestTracesPusher_ctx_Kgo(t *testing.T) {
	t.Run("WithTopic", func(t *testing.T) {
		config := createDefaultConfig().(*Config)
		expectedTopicFromCtx := "my_kgo_topic_from_ctx"
		exp, fakeCluster := newKgoMockTracesExporter(t, *config,
			componenttest.NewNopHost(), expectedTopicFromCtx,
		)

		ctx := topic.WithTopic(t.Context(), expectedTopicFromCtx)
		traces := testdata.GenerateTraces(2)

		err := exp.exportData(ctx, traces)
		require.NoError(t, err)

		records := fetchKgoRecords(t,
			fakeCluster.ListenAddrs(), expectedTopicFromCtx, 1,
		)
		require.Len(t, records, 1, "expected one message to be produced")
		record := records[0]
		assert.Equal(t, expectedTopicFromCtx, record.Topic, "message topic mismatch")
		assert.NotEmpty(t, record.Value)
	})

	t.Run("WithMetadata", func(t *testing.T) {
		config := createDefaultConfig().(*Config)
		config.IncludeMetadataKeys = []string{"x-tenant-id", "x-request-ids"}
		exp, fakeCluster := newKgoMockTracesExporter(t, *config,
			componenttest.NewNopHost(), config.Traces.Topic,
		)

		defaultTopic := config.Traces.Topic // Fallback topic if not overridden
		ctx := client.NewContext(t.Context(), client.Info{
			Metadata: client.NewMetadata(map[string][]string{
				"x-tenant-id":   {"my_tenant_id"},
				"x-request-ids": {"987654321", "0187262"},
				"ignored-key":   {"some-value"}, // This should be ignored
			}),
		})
		traces := testdata.GenerateTraces(1)

		err := exp.exportData(ctx, traces)
		require.NoError(t, err)

		records := fetchKgoRecords(t,
			fakeCluster.ListenAddrs(), defaultTopic, 1,
		)
		require.Len(t, records, 1, "expected one message to be produced")
		record := records[0]
		assert.Equal(t, defaultTopic, record.Topic, "message topic mismatch")
		assert.NotEmpty(t, record.Value)
		assert.ElementsMatch(t, []kgo.RecordHeader{
			{Key: "x-tenant-id", Value: []byte("my_tenant_id")},
			{Key: "x-request-ids", Value: []byte("987654321")},
			{Key: "x-request-ids", Value: []byte("0187262")},
		}, record.Headers, "message headers mismatch")
		assert.Nil(t, record.Key, "expected nil key for this test case")
	})
}

func TestTracesPusher_conf_err(t *testing.T) {
	t.Run("should return permanent err on marshal error", func(t *testing.T) {
		marshalErr := errors.New("marshal configuration error")
		host := extensionsHost{
			component.MustNewID("trace_encoding"): ptraceMarshalerFuncExtension(func(ptrace.Traces) ([]byte, error) {
				return nil, marshalErr
			}),
		}
		config := createDefaultConfig().(*Config)
		config.Traces.Encoding = "trace_encoding"
		exp, _ := newKgoMockTracesExporter(t, *config, host)

		err := exp.exportData(t.Context(), testdata.GenerateTraces(2))

		assert.True(t, consumererror.IsPermanent(err))
	})
}

func TestTracesPusher_partitioning(t *testing.T) {
	input := ptrace.NewTraces()
	resourceSpans := input.ResourceSpans().AppendEmpty()
	scopeSpans := resourceSpans.ScopeSpans().AppendEmpty()
	traceID1 := pcommon.TraceID{1}
	traceID2 := pcommon.TraceID{2}
	span1 := scopeSpans.Spans().AppendEmpty()
	span1.SetTraceID(traceID1)
	span2 := scopeSpans.Spans().AppendEmpty()
	span2.SetTraceID(traceID1)
	span3 := scopeSpans.Spans().AppendEmpty()
	span3.SetTraceID(traceID2)
	span4 := scopeSpans.Spans().AppendEmpty()
	span4.SetTraceID(traceID2)

	t.Run("default_partitioning", func(t *testing.T) {
		config := createDefaultConfig().(*Config)
		exp, fakeCluster := newKgoMockTracesExporter(t, *config, componenttest.NewNopHost(), config.Traces.Topic)
		defer fakeCluster.Close()

		err := exp.exportData(t.Context(), input)
		require.NoError(t, err)

		records := fetchKgoRecords(t, fakeCluster.ListenAddrs(), config.Traces.Topic, 1)
		require.Len(t, records, 1, "expected one message to be produced")
		record := records[0]
		assert.Nil(t, record.Key, "message key should be nil for default partitioning")
	})
	t.Run("jaeger_partitioning", func(t *testing.T) {
		config := createDefaultConfig().(*Config)
		config.Traces.Encoding = "jaeger_json"
		exp, fakeCluster := newKgoMockTracesExporter(t, *config, componenttest.NewNopHost(), config.Traces.Topic)
		defer fakeCluster.Close()

		err := exp.exportData(t.Context(), input)
		require.NoError(t, err)

		// Jaeger encodings produce one message per span,
		// and each one will have the trace ID as the key.
		records := fetchKgoRecords(t, fakeCluster.ListenAddrs(), config.Traces.Topic, 4)
		require.Len(t, records, 4, "expected 4 messages (one per span) for Jaeger encoding")

		var keys [][]byte
		for _, record := range records {
			keys = append(keys, record.Key)
		}
		require.ElementsMatch(t, [][]byte{
			[]byte(traceID1.String()),
			[]byte(traceID1.String()),
			[]byte(traceID2.String()),
			[]byte(traceID2.String()),
		}, keys)
	})
	t.Run("trace_partitioning", func(t *testing.T) {
		config := createDefaultConfig().(*Config)
		config.PartitionTracesByID = true
		exp, fakeCluster := newKgoMockTracesExporter(t, *config, componenttest.NewNopHost(), config.Traces.Topic)
		defer fakeCluster.Close()

		err := exp.exportData(t.Context(), input)
		require.NoError(t, err)

		// We should get one message per trace ID (2 messages total)
		records := fetchKgoRecords(t, fakeCluster.ListenAddrs(), config.Traces.Topic, 2)
		require.Len(t, records, 2, "expected 2 messages (one per trace ID)")

		// Collect keys and traces
		var keys [][]byte
		var traces []ptrace.Traces
		for _, record := range records {
			keys = append(keys, record.Key)

			output, err := (&ptrace.ProtoUnmarshaler{}).UnmarshalTraces(record.Value)
			require.NoError(t, err)
			traces = append(traces, output)
		}

		expected := ptrace.NewTraces()
		scopeSpans1 := expected.ResourceSpans().AppendEmpty().ScopeSpans().AppendEmpty()
		span1.CopyTo(scopeSpans1.Spans().AppendEmpty())
		span2.CopyTo(scopeSpans1.Spans().AppendEmpty())
		scopeSpans2 := expected.ResourceSpans().AppendEmpty().ScopeSpans().AppendEmpty()
		span3.CopyTo(scopeSpans2.Spans().AppendEmpty())
		span4.CopyTo(scopeSpans2.Spans().AppendEmpty())

		// Combine trace spans so we can compare ignoring order.
		require.Len(t, traces, 2)
		combined := traces[0]
		for _, rs := range traces[1].ResourceSpans().All() {
			rs.CopyTo(combined.ResourceSpans().AppendEmpty())
		}
		assert.NoError(t, ptracetest.CompareTraces(
			expected, combined,
			ptracetest.IgnoreResourceSpansOrder(),
			ptracetest.IgnoreScopeSpansOrder(),
			ptracetest.IgnoreSpansOrder(),
		))

		require.Len(t, keys, 2)
		require.ElementsMatch(t, [][]byte{
			[]byte(traceID1.String()),
			[]byte(traceID2.String()),
		}, keys)
	})
}

func TestSignalHeader(t *testing.T) {
	t.Run("shared_topic", func(t *testing.T) {
		const topic = "otlp"
		cluster, clientConfig := kafkatest.NewCluster(t, kfake.SeedTopics(1, topic))
		config := createDefaultConfig().(*Config)
		config.ClientConfig = clientConfig
		config.SignalHeader = true
		config.RecordHeaders = []kafkaclient.RecordHeader{{Name: "tenant", Value: "acme"}}
		config.Logs.Topic = topic
		config.Metrics.Topic = topic
		config.Traces.Topic = topic
		config.Profiles.Topic = topic
		config.QueueBatchConfig = configoptional.None[exporterhelper.QueueBatchConfig]()

		f := NewFactory()
		xf := f.(xexporter.Factory)
		set := exportertest.NewNopSettings(metadata.Type)
		host := componenttest.NewNopHost()
		start := func(exp component.Component) {
			require.NoError(t, exp.Start(t.Context(), host))
			t.Cleanup(func() {
				require.NoError(t, exp.Shutdown(context.Background())) //nolint:usetesting
			})
		}

		traces, err := f.CreateTraces(t.Context(), set, config)
		require.NoError(t, err)
		start(traces)
		require.NoError(t, traces.ConsumeTraces(t.Context(), testdata.GenerateTraces(1)))

		metrics, err := f.CreateMetrics(t.Context(), set, config)
		require.NoError(t, err)
		start(metrics)
		require.NoError(t, metrics.ConsumeMetrics(t.Context(), testdata.GenerateMetrics(1)))

		logs, err := f.CreateLogs(t.Context(), set, config)
		require.NoError(t, err)
		start(logs)
		require.NoError(t, logs.ConsumeLogs(t.Context(), testdata.GenerateLogs(1)))

		profiles, err := xf.CreateProfiles(t.Context(), set, config)
		require.NoError(t, err)
		start(profiles)
		require.NoError(t, profiles.ConsumeProfiles(t.Context(), testdata.GenerateProfiles(1)))

		records := fetchKgoRecords(t, cluster.ListenAddrs(), topic, 4)
		require.Len(t, records, 4)

		got := make(map[string][]byte, len(records))
		for _, rec := range records {
			headers := make(map[string]string, len(rec.Headers))
			for _, h := range rec.Headers {
				headers[h.Key] = string(h.Value)
			}
			assert.Equal(t, "acme", headers["tenant"])
			signal := headers[kafka.SignalHeaderKey]
			require.NotEmpty(t, signal)
			got[signal] = rec.Value
		}
		require.Len(t, got, 4)

		td, err := (&ptrace.ProtoUnmarshaler{}).UnmarshalTraces(got[pipeline.SignalTraces.String()])
		require.NoError(t, err)
		require.Positive(t, td.SpanCount())

		md, err := (&pmetric.ProtoUnmarshaler{}).UnmarshalMetrics(got[pipeline.SignalMetrics.String()])
		require.NoError(t, err)
		require.Positive(t, md.MetricCount())

		ld, err := (&plog.ProtoUnmarshaler{}).UnmarshalLogs(got[pipeline.SignalLogs.String()])
		require.NoError(t, err)
		require.Positive(t, ld.LogRecordCount())

		pd, err := (&pprofile.ProtoUnmarshaler{}).UnmarshalProfiles(got[xpipeline.SignalProfiles.String()])
		require.NoError(t, err)
		require.Positive(t, pd.ResourceProfiles().Len())
	})

	t.Run("disabled", func(t *testing.T) {
		config := createDefaultConfig().(*Config)
		cluster, clientConfig := kafkatest.NewCluster(t, kfake.SeedTopics(1, config.Traces.Topic))
		config.ClientConfig = clientConfig
		config.QueueBatchConfig = configoptional.None[exporterhelper.QueueBatchConfig]()

		exp, err := NewFactory().CreateTraces(t.Context(), exportertest.NewNopSettings(metadata.Type), config)
		require.NoError(t, err)
		require.NoError(t, exp.Start(t.Context(), componenttest.NewNopHost()))
		t.Cleanup(func() {
			require.NoError(t, exp.Shutdown(context.Background())) //nolint:usetesting
		})
		require.NoError(t, exp.ConsumeTraces(t.Context(), testdata.GenerateTraces(1)))

		records := fetchKgoRecords(t, cluster.ListenAddrs(), config.Traces.Topic, 1)
		require.Len(t, records, 1)
		for _, h := range records[0].Headers {
			assert.NotEqual(t, kafka.SignalHeaderKey, h.Key)
		}
	})
}

func TestTracesPusher_marshal_error(t *testing.T) {
	marshalErr := errors.New("failed to marshal")
	host := extensionsHost{
		component.MustNewID("trace_encoding"): ptraceMarshalerFuncExtension(func(ptrace.Traces) ([]byte, error) {
			return nil, marshalErr
		}),
	}
	config := createDefaultConfig().(*Config)
	config.Traces.Encoding = "trace_encoding"
	exp, _ := newKgoMockTracesExporter(t, *config, host)

	err := exp.exportData(t.Context(), testdata.GenerateTraces(2))
	assert.ErrorContains(t, err, marshalErr.Error())
}

func TestMetricsPusher_conf_err(t *testing.T) {
	t.Run("should return permanent err on marshal error", func(t *testing.T) {
		marshalErr := errors.New("marshal configuration error")
		host := extensionsHost{
			component.MustNewID("metric_encoding"): pmetricMarshalerFuncExtension(func(pmetric.Metrics) ([]byte, error) {
				return nil, marshalErr
			}),
		}
		config := createDefaultConfig().(*Config)
		config.Metrics.Encoding = "metric_encoding"
		exp, _ := newKgoMockMetricsExporter(t, *config, host)

		err := exp.exportData(t.Context(), testdata.GenerateMetrics(2))

		assert.True(t, consumererror.IsPermanent(err))
	})
}

func TestMetricsPusher_marshal_error(t *testing.T) {
	marshalErr := errors.New("failed to marshal")
	host := extensionsHost{
		component.MustNewID("metric_encoding"): pmetricMarshalerFuncExtension(func(pmetric.Metrics) ([]byte, error) {
			return nil, marshalErr
		}),
	}
	config := createDefaultConfig().(*Config)
	config.Metrics.Encoding = "metric_encoding"
	exp, _ := newKgoMockMetricsExporter(t, *config, host)

	err := exp.exportData(t.Context(), testdata.GenerateMetrics(2))
	assert.ErrorContains(t, err, marshalErr.Error())
}

func TestMetricsDataPusher_Kgo(t *testing.T) {
	config := createDefaultConfig().(*Config)

	exp, fakeCluster := newKgoMockMetricsExporter(t, *config,
		componenttest.NewNopHost(), config.Metrics.Topic,
	)

	metrics := testdata.GenerateMetrics(2)
	err := exp.exportData(t.Context(), metrics)
	require.NoError(t, err)

	expectedTopic := config.Metrics.Topic

	records := fetchKgoRecords(t,
		fakeCluster.ListenAddrs(), expectedTopic, 1,
	)
	fakeCluster.Close()

	require.Len(t, records, 1, "expected one message to be produced for metrics batch")
	record := records[0]
	assert.Equal(t, expectedTopic, record.Topic, "message topic mismatch")

	assert.NotEmpty(t, record.Value)

	assert.Empty(t, record.Headers, "expected no headers for default config")
	assert.Nil(t, record.Key, "expected nil key for default config")
}

func TestMetricsDataPusher_attr_Kgo(t *testing.T) {
	config := createDefaultConfig().(*Config)
	attributeKey := "my_custom_topic_key_metrics"
	expectedTopicFromAttribute := "topic_from_metrics_attr_kgo"
	config.TopicFromAttribute = attributeKey // This applies to all signals if not overridden per signal
	// For metrics specifically, it would be config.Metrics.TopicFromAttribute if that existed,
	// but TopicFromAttribute is a top-level config in the current Config struct for this exporter.

	exp, fakeCluster := newKgoMockMetricsExporter(t, *config,
		componenttest.NewNopHost(), expectedTopicFromAttribute,
	)

	metrics := testdata.GenerateMetrics(1)
	// Add the attribute to the first resource's attributes
	metrics.ResourceMetrics().At(0).Resource().Attributes().PutStr(attributeKey, expectedTopicFromAttribute)

	err := exp.exportData(t.Context(), metrics)
	require.NoError(t, err)

	consumerSeedBrokers := fakeCluster.ListenAddrs()
	records := fetchKgoRecords(t,
		consumerSeedBrokers, expectedTopicFromAttribute, 1,
	)

	require.Len(t, records, 1, "expected one message to be produced")
	record := records[0]
	assert.Equal(t, expectedTopicFromAttribute, record.Topic, "message should be sent to topic from attribute")

	assert.NotEmpty(t, record.Value)
	assert.Empty(t, record.Headers, "expected no headers for this test case")
	assert.Nil(t, record.Key, "expected nil key for this test case")
}

func TestMetricsDataPusher_ctx_Kgo(t *testing.T) {
	t.Run("WithTopic", func(t *testing.T) {
		config := createDefaultConfig().(*Config)
		expectedTopicFromCtx := "my_kgo_metrics_topic_from_ctx"
		exp, fakeCluster := newKgoMockMetricsExporter(t, *config,
			componenttest.NewNopHost(), expectedTopicFromCtx,
		)

		ctx := topic.WithTopic(t.Context(), expectedTopicFromCtx)
		metrics := testdata.GenerateMetrics(2)

		err := exp.exportData(ctx, metrics)
		require.NoError(t, err)

		consumerSeedBrokers := fakeCluster.ListenAddrs()
		records := fetchKgoRecords(t,
			consumerSeedBrokers, expectedTopicFromCtx, 1,
		)
		require.Len(t, records, 1, "expected one message to be produced")
		record := records[0]
		assert.Equal(t, expectedTopicFromCtx, record.Topic, "message topic mismatch")
		assert.NotEmpty(t, record.Value)
	})

	t.Run("WithMetadata", func(t *testing.T) {
		config := createDefaultConfig().(*Config)
		config.IncludeMetadataKeys = []string{"x-metrics-tenant-id", "x-metrics-req-id"}
		exp, fakeCluster := newKgoMockMetricsExporter(t, *config,
			componenttest.NewNopHost(), config.Metrics.Topic,
		)

		ctx := client.NewContext(t.Context(), client.Info{
			Metadata: client.NewMetadata(map[string][]string{
				"x-metrics-tenant-id": {"metrics_tenant"},
				"x-metrics-req-id":    {"req123", "req456"},
				"ignored-key":         {"some-value"},
			}),
		})
		metrics := testdata.GenerateMetrics(1)

		err := exp.exportData(ctx, metrics)
		require.NoError(t, err)

		consumerSeedBrokers := fakeCluster.ListenAddrs()
		records := fetchKgoRecords(t,
			consumerSeedBrokers, config.Metrics.Topic, 1,
		)
		require.Len(t, records, 1, "expected one message to be produced")
		record := records[0]
		assert.Equal(t, config.Metrics.Topic, record.Topic, "message topic mismatch")
		assert.NotEmpty(t, record.Value)

		expectedHeaders := []kgo.RecordHeader{
			{Key: "x-metrics-tenant-id", Value: []byte("metrics_tenant")},
			{Key: "x-metrics-req-id", Value: []byte("req123")},
			{Key: "x-metrics-req-id", Value: []byte("req456")},
		}
		assert.ElementsMatch(t, expectedHeaders, record.Headers, "message headers mismatch")
	})
}

func TestLogsDataPusher_attr_Kgo(t *testing.T) {
	config := createDefaultConfig().(*Config)
	attributeKey := "my_custom_topic_key_logs"
	expectedTopicFromAttribute := "topic_from_logs_attr_kgo"
	config.TopicFromAttribute = attributeKey

	exp, fakeCluster := newKgoMockLogsExporter(t, *config,
		componenttest.NewNopHost(), expectedTopicFromAttribute,
	)

	logs := testdata.GenerateLogs(1)
	logs.ResourceLogs().At(0).Resource().Attributes().PutStr(attributeKey, expectedTopicFromAttribute)

	err := exp.exportData(t.Context(), logs)
	require.NoError(t, err)

	records := fetchKgoRecords(t,
		fakeCluster.ListenAddrs(), expectedTopicFromAttribute, 1,
	)
	fakeCluster.Close()

	require.Len(t, records, 1, "expected one message to be produced, got %d", len(records))
	record := records[0]
	assert.Equal(t, expectedTopicFromAttribute, record.Topic, "message topic mismatch")

	assert.NotEmpty(t, record.Value)
	assert.Empty(t, record.Headers, "expected no headers for this test case")
	assert.Nil(t, record.Key, "expected nil key for this test case")
}

func TestLogsDataPusher_ctx_Kgo(t *testing.T) {
	t.Run("WithTopic", func(t *testing.T) {
		config := createDefaultConfig().(*Config)
		expectedTopicFromCtx := "my_kgo_logs_topic_from_ctx"
		exp, fakeCluster := newKgoMockLogsExporter(t, *config,
			componenttest.NewNopHost(), expectedTopicFromCtx,
		)

		ctx := topic.WithTopic(t.Context(), expectedTopicFromCtx)
		logs := testdata.GenerateLogs(2)

		err := exp.exportData(ctx, logs)
		require.NoError(t, err)

		records := fetchKgoRecords(t,
			fakeCluster.ListenAddrs(), expectedTopicFromCtx, 1,
		)
		require.Len(t, records, 1, "expected one message to be produced")
		record := records[0]
		assert.Equal(t, expectedTopicFromCtx, record.Topic, "message topic mismatch")
		assert.NotEmpty(t, record.Value)
	})

	t.Run("WithMetadata", func(t *testing.T) {
		config := createDefaultConfig().(*Config)
		config.IncludeMetadataKeys = []string{"x-tenant-id", "x-request-ids"}
		exp, fakeCluster := newKgoMockLogsExporter(t, *config,
			componenttest.NewNopHost(), config.Logs.Topic,
		)

		defaultTopic := config.Logs.Topic // Fallback topic if not overridden
		ctx := client.NewContext(t.Context(), client.Info{
			Metadata: client.NewMetadata(map[string][]string{
				"x-tenant-id":   {"my_tenant_id"},
				"x-request-ids": {"987654321", "0187262"},
				"ignored-key":   {"some-value"}, // This should be ignored
			}),
		})
		logs := testdata.GenerateLogs(1)

		err := exp.exportData(ctx, logs)
		require.NoError(t, err)

		records := fetchKgoRecords(t,
			fakeCluster.ListenAddrs(), defaultTopic, 1,
		)
		require.Len(t, records, 1, "expected one message to be produced")
		record := records[0]
		assert.Equal(t, defaultTopic, record.Topic, "message topic mismatch")
		assert.NotEmpty(t, record.Value)
		expectedHeaders := []kgo.RecordHeader{
			{Key: "x-tenant-id", Value: []byte("my_tenant_id")},
			{Key: "x-request-ids", Value: []byte("987654321")},
			{Key: "x-request-ids", Value: []byte("0187262")},
		}
		assert.ElementsMatch(t, expectedHeaders, record.Headers, "message headers mismatch")
	})

	// Produce message that exceeds MaxMessageBytes to trigger a permanent non-retriable error.
	t.Run("WithNonRetriableError", func(t *testing.T) {
		config := createDefaultConfig().(*Config)
		config.Producer.MaxMessageBytes = 512
		exp, fakeCluster := newKgoMockLogsExporter(t, *config,
			componenttest.NewNopHost(), config.Logs.Topic,
		)
		defer fakeCluster.Close()

		// ensure we have a big payload to trigger the error
		logs := testdata.GenerateLogs(20)

		err := exp.exportData(t.Context(), logs)
		require.ErrorAs(t, err, &kerr.MessageTooLarge, "expected MessageTooLarge error")
		assert.True(t, consumererror.IsPermanent(err), "expected permanent error")
	})

	// Produce message to an unknown topic to trigger a retriable error.
	t.Run("WithRetriableError", func(t *testing.T) {
		config := createDefaultConfig().(*Config)
		exp, fakeCluster := newKgoMockLogsExporter(t, *config,
			componenttest.NewNopHost(), "non_existing_topic",
		)
		defer fakeCluster.Close()

		logs := testdata.GenerateLogs(1)

		err := exp.exportData(t.Context(), logs)
		require.ErrorAs(t, err, &kerr.UnknownTopicOrPartition, "expected UnknownTopicOrPartition error")
		assert.False(t, consumererror.IsPermanent(err), "expected retriable error")
	})
}

func TestLogsPusher_conf_err(t *testing.T) {
	t.Run("should return permanent err on marshal error", func(t *testing.T) {
		marshalErr := errors.New("marshal configuration error")
		host := extensionsHost{
			component.MustNewID("log_encoding"): plogMarshalerFuncExtension(func(plog.Logs) ([]byte, error) {
				return nil, marshalErr
			}),
		}
		config := createDefaultConfig().(*Config)
		config.Logs.Encoding = "log_encoding"
		exp, _ := newKgoMockLogsExporter(t, *config, host)

		err := exp.exportData(t.Context(), testdata.GenerateLogs(2))

		assert.True(t, consumererror.IsPermanent(err))
	})
}

func TestLogsPusher_marshal_error(t *testing.T) {
	marshalErr := errors.New("failed to marshal")
	host := extensionsHost{
		component.MustNewID("log_encoding"): plogMarshalerFuncExtension(func(plog.Logs) ([]byte, error) {
			return nil, marshalErr
		}),
	}
	config := createDefaultConfig().(*Config)
	config.Logs.Encoding = "log_encoding"
	exp, _ := newKgoMockLogsExporter(t, *config, host)

	err := exp.exportData(t.Context(), testdata.GenerateLogs(2))
	assert.ErrorContains(t, err, marshalErr.Error())
}

func TestProfilesPusher_attr_Kgo(t *testing.T) {
	config := createDefaultConfig().(*Config)
	attributeKey := "my_custom_topic_key_profile"
	expectedTopicFromAttribute := "topic_from_profiles_attr_kgo"
	config.TopicFromAttribute = attributeKey

	exp, fakeCluster := newKgoMockProfilesExporter(t, *config,
		componenttest.NewNopHost(), expectedTopicFromAttribute,
	)

	profiles := testdata.GenerateProfiles(1)
	profiles.ResourceProfiles().At(0).Resource().Attributes().PutStr(attributeKey, expectedTopicFromAttribute)

	err := exp.exportData(t.Context(), profiles)
	require.NoError(t, err)

	records := fetchKgoRecords(t,
		fakeCluster.ListenAddrs(), expectedTopicFromAttribute, 1,
	)
	fakeCluster.Close()

	require.Len(t, records, 1, "expected one message to be produced, got %d", len(records))
	record := records[0]
	assert.Equal(t, expectedTopicFromAttribute, record.Topic, "message topic mismatch")

	assert.NotEmpty(t, record.Value)
	assert.Empty(t, record.Headers, "expected no headers for this test case")
	assert.Nil(t, record.Key, "expected nil key for this test case")
}

func TestProfilesPusher_ctx_Kgo(t *testing.T) {
	t.Run("WithTopic", func(t *testing.T) {
		config := createDefaultConfig().(*Config)
		expectedTopicFromCtx := "my_kgo_topic_from_ctx"
		exp, fakeCluster := newKgoMockProfilesExporter(t, *config,
			componenttest.NewNopHost(), expectedTopicFromCtx,
		)

		ctx := topic.WithTopic(t.Context(), expectedTopicFromCtx)
		profiles := testdata.GenerateProfiles(2)

		err := exp.exportData(ctx, profiles)
		require.NoError(t, err)

		records := fetchKgoRecords(t,
			fakeCluster.ListenAddrs(), expectedTopicFromCtx, 1,
		)
		require.Len(t, records, 1, "expected one message to be produced")
		record := records[0]
		assert.Equal(t, expectedTopicFromCtx, record.Topic, "message topic mismatch")
		assert.NotEmpty(t, record.Value)
	})

	t.Run("WithMetadata", func(t *testing.T) {
		config := createDefaultConfig().(*Config)
		config.IncludeMetadataKeys = []string{"x-tenant-id", "x-request-ids"}
		exp, fakeCluster := newKgoMockProfilesExporter(t, *config,
			componenttest.NewNopHost(), config.Profiles.Topic,
		)

		defaultTopic := config.Profiles.Topic // Fallback topic if not overridden
		ctx := client.NewContext(t.Context(), client.Info{
			Metadata: client.NewMetadata(map[string][]string{
				"x-tenant-id":   {"my_tenant_id"},
				"x-request-ids": {"987654321", "0187262"},
				"ignored-key":   {"some-value"}, // This should be ignored
			}),
		})
		profiles := testdata.GenerateProfiles(1)

		err := exp.exportData(ctx, profiles)
		require.NoError(t, err)

		records := fetchKgoRecords(t,
			fakeCluster.ListenAddrs(), defaultTopic, 1,
		)
		require.Len(t, records, 1, "expected one message to be produced")
		record := records[0]
		assert.Equal(t, defaultTopic, record.Topic, "message topic mismatch")
		assert.NotEmpty(t, record.Value)
		assert.ElementsMatch(t, []kgo.RecordHeader{
			{Key: "x-tenant-id", Value: []byte("my_tenant_id")},
			{Key: "x-request-ids", Value: []byte("987654321")},
			{Key: "x-request-ids", Value: []byte("0187262")},
		}, record.Headers, "message headers mismatch")
		assert.Nil(t, record.Key, "expected nil key for this test case")
	})
}

func TestProfilesPusher_conf_err(t *testing.T) {
	t.Run("should return permanent err on marshal error", func(t *testing.T) {
		marshalErr := errors.New("marshal configuration error")
		host := extensionsHost{
			component.MustNewID("profile_encoding"): pprofileMarshalerFuncExtension(func(pprofile.Profiles) ([]byte, error) {
				return nil, marshalErr
			}),
		}
		config := createDefaultConfig().(*Config)
		config.Profiles.Encoding = "profile_encoding"
		exp, _ := newKgoMockProfilesExporter(t, *config, host)

		err := exp.exportData(t.Context(), testdata.GenerateProfiles(2))

		assert.True(t, consumererror.IsPermanent(err))
	})
}

func TestProfilesPusher_marshal_error(t *testing.T) {
	marshalErr := errors.New("failed to marshal")
	host := extensionsHost{
		component.MustNewID("profile_encoding"): pprofileMarshalerFuncExtension(func(pprofile.Profiles) ([]byte, error) {
			return nil, marshalErr
		}),
	}
	config := createDefaultConfig().(*Config)
	config.Profiles.Encoding = "profile_encoding"
	exp, _ := newKgoMockProfilesExporter(t, *config, host)

	err := exp.exportData(t.Context(), testdata.GenerateProfiles(2))
	assert.ErrorContains(t, err, marshalErr.Error())
}

func Test_GetTopic(t *testing.T) {
	tests := []struct {
		name               string
		topicFromAttribute string
		signalCfg          SignalConfig
		ctx                context.Context
		resource           any
		wantTopic          string
	}{
		// topicFromAttribute tests.
		{
			name:               "Valid metric attribute, return topic name",
			topicFromAttribute: "resource-attr",
			signalCfg:          SignalConfig{Topic: "defaultTopic"},
			ctx:                topic.WithTopic(t.Context(), "context-topic"),
			resource:           testdata.GenerateMetrics(1).ResourceMetrics(),
			wantTopic:          "resource-attr-val-1",
		},
		{
			name:               "Valid trace attribute, return topic name",
			topicFromAttribute: "resource-attr",
			signalCfg:          SignalConfig{Topic: "defaultTopic"},
			ctx:                topic.WithTopic(t.Context(), "context-topic"),
			resource:           testdata.GenerateTraces(1).ResourceSpans(),
			wantTopic:          "resource-attr-val-1",
		},
		{
			name:               "Valid log attribute, return topic name",
			topicFromAttribute: "resource-attr",
			signalCfg:          SignalConfig{Topic: "defaultTopic"},
			ctx:                topic.WithTopic(t.Context(), "context-topic"),
			resource:           testdata.GenerateLogs(1).ResourceLogs(),
			wantTopic:          "resource-attr-val-1",
		},
		{
			name:               "Attribute not found",
			topicFromAttribute: "nonexistent_attribute",
			signalCfg:          SignalConfig{Topic: "defaultTopic"},
			ctx:                t.Context(),
			resource:           testdata.GenerateMetrics(1).ResourceMetrics(),
			wantTopic:          "defaultTopic",
		},
		// Nonexistent attribute tests.
		{
			name:               "Valid metric context, return topic name",
			topicFromAttribute: "nonexistent_attribute",
			signalCfg:          SignalConfig{Topic: "defaultTopic"},
			ctx:                topic.WithTopic(t.Context(), "context-topic"),
			resource:           testdata.GenerateMetrics(1).ResourceMetrics(),
			wantTopic:          "context-topic",
		},
		{
			name:               "Valid trace context, return topic name",
			topicFromAttribute: "nonexistent_attribute",
			signalCfg:          SignalConfig{Topic: "defaultTopic"},
			ctx:                topic.WithTopic(t.Context(), "context-topic"),
			resource:           testdata.GenerateTraces(1).ResourceSpans(),
			wantTopic:          "context-topic",
		},
		{
			name:               "Valid log context, return topic name",
			topicFromAttribute: "nonexistent_attribute",
			signalCfg:          SignalConfig{Topic: "defaultTopic"},
			ctx:                topic.WithTopic(t.Context(), "context-topic"),
			resource:           testdata.GenerateLogs(1).ResourceLogs(),
			wantTopic:          "context-topic",
		},
		// Generic known failure modes.
		{
			name:               "Attribute not found",
			topicFromAttribute: "nonexistent_attribute",
			signalCfg:          SignalConfig{Topic: "defaultTopic"},
			ctx:                t.Context(),
			resource:           testdata.GenerateMetrics(1).ResourceMetrics(),
			wantTopic:          "defaultTopic",
		},
		{
			name:      "TopicFromAttribute, return default topic",
			ctx:       t.Context(),
			signalCfg: SignalConfig{Topic: "defaultTopic"},
			resource:  testdata.GenerateMetrics(1).ResourceMetrics(),
			wantTopic: "defaultTopic",
		},
		// topicFromMetadata tests.
		{
			name: "Metrics topic from metadata",
			signalCfg: SignalConfig{
				Topic:                "defaultTopic",
				TopicFromMetadataKey: "metrics_topic_metadata",
			},
			ctx: client.NewContext(t.Context(),
				client.Info{Metadata: client.NewMetadata(map[string][]string{
					"metrics_topic_metadata": {"my_metrics_topic"},
				})},
			),
			resource:  testdata.GenerateMetrics(1).ResourceMetrics(),
			wantTopic: "my_metrics_topic",
		},
		{
			name: "Logs topic from metadata",
			signalCfg: SignalConfig{
				Topic:                "defaultTopic",
				TopicFromMetadataKey: "logs_topic_metadata",
			},
			ctx: client.NewContext(t.Context(),
				client.Info{Metadata: client.NewMetadata(map[string][]string{
					"logs_topic_metadata": {"my_logs_topic"},
				})},
			),
			resource:  testdata.GenerateLogs(1).ResourceLogs(),
			wantTopic: "my_logs_topic",
		},
		{
			name: "Traces topic from metadata",
			signalCfg: SignalConfig{
				Topic:                "defaultTopic",
				TopicFromMetadataKey: "traces_topic_metadata",
			},
			ctx: client.NewContext(t.Context(),
				client.Info{Metadata: client.NewMetadata(map[string][]string{
					"traces_topic_metadata": {"my_traces_topic"},
				})},
			),
			resource:  testdata.GenerateTraces(1).ResourceSpans(),
			wantTopic: "my_traces_topic",
		},
		{
			name: "metadata key not found uses default topic",
			signalCfg: SignalConfig{
				Topic:                "defaultTopic",
				TopicFromMetadataKey: "key not found",
			},
			ctx: client.NewContext(t.Context(),
				client.Info{Metadata: client.NewMetadata(map[string][]string{
					"traces_topic_metadata": {"my_traces_topic"},
				})},
			),
			resource:  testdata.GenerateTraces(1).ResourceSpans(),
			wantTopic: "defaultTopic",
		},
	}

	for i := range tests {
		t.Run(tests[i].name, func(t *testing.T) {
			topic := ""
			switch r := tests[i].resource.(type) {
			case pmetric.ResourceMetricsSlice:
				topic = getTopic[pmetric.ResourceMetrics](tests[i].ctx, tests[i].signalCfg, tests[i].topicFromAttribute, r.All())
			case ptrace.ResourceSpansSlice:
				topic = getTopic[ptrace.ResourceSpans](tests[i].ctx, tests[i].signalCfg, tests[i].topicFromAttribute, r.All())
			case plog.ResourceLogsSlice:
				topic = getTopic[plog.ResourceLogs](tests[i].ctx, tests[i].signalCfg, tests[i].topicFromAttribute, r.All())
			}
			assert.Equal(t, tests[i].wantTopic, topic)
		})
	}
}

func TestGetMessageKey(t *testing.T) {
	tests := []struct {
		name      string
		signalCfg SignalConfig
		ctx       context.Context
		wantKey   []byte
	}{
		{
			name:      "not configured returns nil",
			signalCfg: SignalConfig{},
			ctx:       t.Context(),
			wantKey:   nil,
		},
		{
			name: "metadata key present",
			signalCfg: SignalConfig{
				MessageKeyFromMetadataKey: "my_partition_key",
			},
			ctx: client.NewContext(t.Context(),
				client.Info{Metadata: client.NewMetadata(map[string][]string{
					"my_partition_key": {"tenant-123"},
				})},
			),
			wantKey: []byte("tenant-123"),
		},
		{
			name: "metadata key not found returns nil",
			signalCfg: SignalConfig{
				MessageKeyFromMetadataKey: "my_partition_key",
			},
			ctx: client.NewContext(t.Context(),
				client.Info{Metadata: client.NewMetadata(map[string][]string{
					"other_key": {"tenant-123"},
				})},
			),
			wantKey: nil,
		},
		{
			name: "empty metadata value returns nil",
			signalCfg: SignalConfig{
				MessageKeyFromMetadataKey: "my_partition_key",
			},
			ctx: client.NewContext(t.Context(),
				client.Info{Metadata: client.NewMetadata(map[string][]string{
					"my_partition_key": {""},
				})},
			),
			wantKey: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.wantKey, getMessageKey(tt.ctx, tt.signalCfg))
		})
	}
}

func TestMessageKeyFromMetadataKey(t *testing.T) {
	const metadataKey = "kafka_message_key"
	const keyValue = "my-partition-key"

	metaCtx := client.NewContext(t.Context(),
		client.Info{Metadata: client.NewMetadata(map[string][]string{
			metadataKey: {keyValue},
		})},
	)

	t.Run("logs", func(t *testing.T) {
		config := createDefaultConfig().(*Config)
		config.Logs.MessageKeyFromMetadataKey = metadataKey
		exp, fakeCluster := newKgoMockLogsExporter(t, *config,
			componenttest.NewNopHost(), config.Logs.Topic)
		defer fakeCluster.Close()

		input := testdata.GenerateLogs(1)
		require.NoError(t, exp.exportData(metaCtx, input))

		records := fetchKgoRecords(t, fakeCluster.ListenAddrs(), config.Logs.Topic, 1)
		require.Len(t, records, 1)
		assert.Equal(t, []byte(keyValue), records[0].Key)
	})

	t.Run("metrics", func(t *testing.T) {
		config := createDefaultConfig().(*Config)
		config.Metrics.MessageKeyFromMetadataKey = metadataKey
		exp, fakeCluster := newKgoMockMetricsExporter(t, *config,
			componenttest.NewNopHost(), config.Metrics.Topic)
		defer fakeCluster.Close()

		input := testdata.GenerateMetrics(1)
		require.NoError(t, exp.exportData(metaCtx, input))

		records := fetchKgoRecords(t, fakeCluster.ListenAddrs(), config.Metrics.Topic, 1)
		require.Len(t, records, 1)
		assert.Equal(t, []byte(keyValue), records[0].Key)
	})

	t.Run("traces", func(t *testing.T) {
		config := createDefaultConfig().(*Config)
		config.Traces.MessageKeyFromMetadataKey = metadataKey
		exp, fakeCluster := newKgoMockTracesExporter(t, *config,
			componenttest.NewNopHost(), config.Traces.Topic)
		defer fakeCluster.Close()

		input := testdata.GenerateTraces(1)
		require.NoError(t, exp.exportData(metaCtx, input))

		records := fetchKgoRecords(t, fakeCluster.ListenAddrs(), config.Traces.Topic, 1)
		require.Len(t, records, 1)
		assert.Equal(t, []byte(keyValue), records[0].Key)
	})

	t.Run("profiles", func(t *testing.T) {
		config := createDefaultConfig().(*Config)
		config.Profiles.MessageKeyFromMetadataKey = metadataKey
		exp, fakeCluster := newKgoMockProfilesExporter(t, *config,
			componenttest.NewNopHost(), config.Profiles.Topic)
		defer fakeCluster.Close()

		input := testdata.GenerateProfiles(1)
		require.NoError(t, exp.exportData(metaCtx, input))

		records := fetchKgoRecords(t, fakeCluster.ListenAddrs(), config.Profiles.Topic, 1)
		require.Len(t, records, 1)
		assert.Equal(t, []byte(keyValue), records[0].Key)
	})

	t.Run("metadata absent leaves key nil", func(t *testing.T) {
		config := createDefaultConfig().(*Config)
		config.Logs.MessageKeyFromMetadataKey = "absent_key"
		exp, fakeCluster := newKgoMockLogsExporter(t, *config,
			componenttest.NewNopHost(), config.Logs.Topic)
		defer fakeCluster.Close()

		input := testdata.GenerateLogs(1)
		require.NoError(t, exp.exportData(metaCtx, input))

		records := fetchKgoRecords(t, fakeCluster.ListenAddrs(), config.Logs.Topic, 1)
		require.Len(t, records, 1)
		assert.Nil(t, records[0].Key)
	})
}

func TestLogsPusher_partitioning(t *testing.T) {
	// Build input with 2 distinct resources, each with 1 scope + 1 log record.
	input := plog.NewLogs()

	rl1 := input.ResourceLogs().AppendEmpty()
	rl1.Resource().Attributes().PutStr("service.name", "svc-a")
	lr1 := rl1.ScopeLogs().AppendEmpty().LogRecords().AppendEmpty()
	lr1.Body().SetStr("log from svc-a")

	rl2 := input.ResourceLogs().AppendEmpty()
	rl2.Resource().Attributes().PutStr("service.name", "svc-b")
	lr2 := rl2.ScopeLogs().AppendEmpty().LogRecords().AppendEmpty()
	lr2.Body().SetStr("log from svc-b")

	t.Run("default_no_partitioning", func(t *testing.T) {
		config := createDefaultConfig().(*Config)
		exp, fakeCluster := newKgoMockLogsExporter(t, *config,
			componenttest.NewNopHost(), config.Logs.Topic)
		defer fakeCluster.Close()

		err := exp.exportData(t.Context(), input)
		require.NoError(t, err)

		records := fetchKgoRecords(t, fakeCluster.ListenAddrs(), config.Logs.Topic, 1)
		require.Len(t, records, 1, "expected one message (no partitioning)")
		assert.Nil(t, records[0].Key, "key should be nil for default partitioning")
	})

	t.Run("resource_partitioning", func(t *testing.T) {
		config := createDefaultConfig().(*Config)
		config.PartitionLogsByResourceAttributes = true
		exp, fakeCluster := newKgoMockLogsExporter(t, *config,
			componenttest.NewNopHost(), config.Logs.Topic)
		defer fakeCluster.Close()

		err := exp.exportData(t.Context(), input)
		require.NoError(t, err)

		// 2 resources -> 2 messages.
		records := fetchKgoRecords(t, fakeCluster.ListenAddrs(), config.Logs.Topic, 2)
		require.Len(t, records, 2, "expected 2 messages (one per resource)")

		// Each record must have a non-nil key (the resource attribute hash).
		var keys [][]byte
		var allLogs []plog.Logs
		for _, record := range records {
			assert.NotNil(t, record.Key, "partition key must not be nil")
			keys = append(keys, record.Key)

			output, err := (&plog.ProtoUnmarshaler{}).UnmarshalLogs(record.Value)
			require.NoError(t, err)
			allLogs = append(allLogs, output)
		}

		// Keys must be distinct (different resource attributes -> different hash).
		assert.NotEqual(t, keys[0], keys[1], "keys for distinct resources must differ")

		// Combine deserialized logs for content comparison.
		combined := allLogs[0]
		for _, l := range allLogs[1:] {
			for _, rl := range l.ResourceLogs().All() {
				rl.CopyTo(combined.ResourceLogs().AppendEmpty())
			}
		}
		assert.NoError(t, plogtest.CompareLogs(
			input, combined,
			plogtest.IgnoreResourceLogsOrder(),
			plogtest.IgnoreScopeLogsOrder(),
			plogtest.IgnoreLogRecordsOrder(),
		))
	})
}

func TestMetricsPusher_partitioning(t *testing.T) {
	// Build input with 3 distinct resources, each with 1 gauge metric.
	input := pmetric.NewMetrics()

	rm1 := input.ResourceMetrics().AppendEmpty()
	rm1.Resource().Attributes().PutStr("host.name", "host-1")
	m1 := rm1.ScopeMetrics().AppendEmpty().Metrics().AppendEmpty()
	m1.SetName("cpu.utilization")
	m1.SetEmptyGauge().DataPoints().AppendEmpty().SetIntValue(42)

	rm2 := input.ResourceMetrics().AppendEmpty()
	rm2.Resource().Attributes().PutStr("host.name", "host-2")
	m2 := rm2.ScopeMetrics().AppendEmpty().Metrics().AppendEmpty()
	m2.SetName("cpu.utilization")
	m2.SetEmptyGauge().DataPoints().AppendEmpty().SetIntValue(84)

	rm3 := input.ResourceMetrics().AppendEmpty()
	rm3.Resource().Attributes().PutStr("host.name", "host-3")
	m3 := rm3.ScopeMetrics().AppendEmpty().Metrics().AppendEmpty()
	m3.SetName("cpu.utilization")
	m3.SetEmptyGauge().DataPoints().AppendEmpty().SetIntValue(13)

	t.Run("default_no_partitioning", func(t *testing.T) {
		config := createDefaultConfig().(*Config)
		exp, fakeCluster := newKgoMockMetricsExporter(t, *config,
			componenttest.NewNopHost(), config.Metrics.Topic)
		defer fakeCluster.Close()

		err := exp.exportData(t.Context(), input)
		require.NoError(t, err)

		records := fetchKgoRecords(t, fakeCluster.ListenAddrs(), config.Metrics.Topic, 1)
		require.Len(t, records, 1, "expected one message (no partitioning)")
		assert.Nil(t, records[0].Key, "key should be nil for default partitioning")
	})

	t.Run("resource_partitioning", func(t *testing.T) {
		config := createDefaultConfig().(*Config)
		config.PartitionMetricsByResourceAttributes = true
		exp, fakeCluster := newKgoMockMetricsExporter(t, *config,
			componenttest.NewNopHost(), config.Metrics.Topic)
		defer fakeCluster.Close()

		err := exp.exportData(t.Context(), input)
		require.NoError(t, err)

		// 3 resources -> 3 messages.
		records := fetchKgoRecords(t, fakeCluster.ListenAddrs(), config.Metrics.Topic, 3)
		require.Len(t, records, 3, "expected 3 messages (one per resource)")

		// Each record must have a non-nil key.
		keySet := make(map[string]struct{})
		var allMetrics []pmetric.Metrics
		for _, record := range records {
			assert.NotNil(t, record.Key, "partition key must not be nil")
			keySet[string(record.Key)] = struct{}{}

			output, err := (&pmetric.ProtoUnmarshaler{}).UnmarshalMetrics(record.Value)
			require.NoError(t, err)
			allMetrics = append(allMetrics, output)
		}

		// All 3 keys must be distinct.
		assert.Len(t, keySet, 3, "keys for distinct resources must all differ")

		// Combine deserialized metrics for content comparison.
		combined := allMetrics[0]
		for _, md := range allMetrics[1:] {
			for _, rm := range md.ResourceMetrics().All() {
				rm.CopyTo(combined.ResourceMetrics().AppendEmpty())
			}
		}
		assert.NoError(t, pmetrictest.CompareMetrics(
			input, combined,
			pmetrictest.IgnoreResourceMetricsOrder(),
			pmetrictest.IgnoreScopeMetricsOrder(),
			pmetrictest.IgnoreMetricsOrder(),
		))
	})
}

func TestPartitionData_TopicFromAttributeSplitsMetrics(t *testing.T) {
	cfg := Config{TopicFromAttribute: "k8s.namespace.name"}
	e := &kafkaMetricsMessenger{config: cfg}

	md := pmetric.NewMetrics()
	r1 := md.ResourceMetrics().AppendEmpty()
	r1.Resource().Attributes().PutStr("k8s.namespace.name", "ns-alpha")
	r1.ScopeMetrics().AppendEmpty().Metrics().AppendEmpty()
	r2 := md.ResourceMetrics().AppendEmpty()
	r2.Resource().Attributes().PutStr("k8s.namespace.name", "ns-beta")
	r2.ScopeMetrics().AppendEmpty().Metrics().AppendEmpty()

	var chunks []pmetric.Metrics
	var keys [][]byte
	for key, data := range e.partitionData(md) {
		clone := pmetric.NewMetrics()
		data.CopyTo(clone)
		chunks = append(chunks, clone)
		keys = append(keys, key)
	}

	require.Len(t, chunks, 2, "should yield one chunk per resource")
	require.Nil(t, keys[0], "key should be nil (no explicit partitioning)")
	require.Nil(t, keys[1], "key should be nil (no explicit partitioning)")

	// Each chunk should have exactly one ResourceMetrics.
	require.Equal(t, 1, chunks[0].ResourceMetrics().Len())
	require.Equal(t, 1, chunks[1].ResourceMetrics().Len())

	// Verify each chunk carries the correct resource attribute.
	v0, _ := chunks[0].ResourceMetrics().At(0).Resource().Attributes().Get("k8s.namespace.name")
	v1, _ := chunks[1].ResourceMetrics().At(0).Resource().Attributes().Get("k8s.namespace.name")
	require.Equal(t, "ns-alpha", v0.Str())
	require.Equal(t, "ns-beta", v1.Str())
}

func TestPartitionData_TopicFromAttributeSplitsLogs(t *testing.T) {
	cfg := Config{TopicFromAttribute: "k8s.namespace.name"}
	e := &kafkaLogsMessenger{config: cfg}

	ld := plog.NewLogs()
	r1 := ld.ResourceLogs().AppendEmpty()
	r1.Resource().Attributes().PutStr("k8s.namespace.name", "ns-alpha")
	r1.ScopeLogs().AppendEmpty().LogRecords().AppendEmpty()
	r2 := ld.ResourceLogs().AppendEmpty()
	r2.Resource().Attributes().PutStr("k8s.namespace.name", "ns-beta")
	r2.ScopeLogs().AppendEmpty().LogRecords().AppendEmpty()

	var count int
	for range e.partitionData(ld) {
		count++
	}
	require.Equal(t, 2, count, "should yield one chunk per resource")
}

func TestPartitionData_TopicFromAttributeSplitsTraces(t *testing.T) {
	cfg := Config{TopicFromAttribute: "k8s.namespace.name"}
	e := &kafkaTracesMessenger{config: cfg}

	td := ptrace.NewTraces()
	r1 := td.ResourceSpans().AppendEmpty()
	r1.Resource().Attributes().PutStr("k8s.namespace.name", "ns-alpha")
	r1.ScopeSpans().AppendEmpty().Spans().AppendEmpty()
	r2 := td.ResourceSpans().AppendEmpty()
	r2.Resource().Attributes().PutStr("k8s.namespace.name", "ns-beta")
	r2.ScopeSpans().AppendEmpty().Spans().AppendEmpty()

	var chunks []ptrace.Traces
	var keys [][]byte
	for key, data := range e.partitionData(td) {
		clone := ptrace.NewTraces()
		data.CopyTo(clone)
		chunks = append(chunks, clone)
		keys = append(keys, key)
	}

	require.Len(t, chunks, 2, "should yield one chunk per resource")
	require.Nil(t, keys[0], "key should be nil (no explicit partitioning)")
	require.Nil(t, keys[1], "key should be nil (no explicit partitioning)")

	require.Equal(t, 1, chunks[0].ResourceSpans().Len())
	require.Equal(t, 1, chunks[1].ResourceSpans().Len())

	v0, _ := chunks[0].ResourceSpans().At(0).Resource().Attributes().Get("k8s.namespace.name")
	v1, _ := chunks[1].ResourceSpans().At(0).Resource().Attributes().Get("k8s.namespace.name")
	require.Equal(t, "ns-alpha", v0.Str())
	require.Equal(t, "ns-beta", v1.Str())
}

func TestPartitionData_TopicFromAttributeSplitsProfiles(t *testing.T) {
	cfg := Config{TopicFromAttribute: "k8s.namespace.name"}
	e := &kafkaProfilesMessenger{config: cfg}

	pd := pprofile.NewProfiles()
	r1 := pd.ResourceProfiles().AppendEmpty()
	r1.Resource().Attributes().PutStr("k8s.namespace.name", "ns-alpha")
	r1.ScopeProfiles().AppendEmpty().Profiles().AppendEmpty()
	r2 := pd.ResourceProfiles().AppendEmpty()
	r2.Resource().Attributes().PutStr("k8s.namespace.name", "ns-beta")
	r2.ScopeProfiles().AppendEmpty().Profiles().AppendEmpty()

	var chunks []pprofile.Profiles
	var keys [][]byte
	for key, data := range e.partitionData(pd) {
		clone := pprofile.NewProfiles()
		data.CopyTo(clone)
		chunks = append(chunks, clone)
		keys = append(keys, key)
	}

	require.Len(t, chunks, 2, "should yield one chunk per resource")
	require.Nil(t, keys[0], "key should be nil (no explicit partitioning)")
	require.Nil(t, keys[1], "key should be nil (no explicit partitioning)")

	require.Equal(t, 1, chunks[0].ResourceProfiles().Len())
	require.Equal(t, 1, chunks[1].ResourceProfiles().Len())

	v0, _ := chunks[0].ResourceProfiles().At(0).Resource().Attributes().Get("k8s.namespace.name")
	v1, _ := chunks[1].ResourceProfiles().At(0).Resource().Attributes().Get("k8s.namespace.name")
	require.Equal(t, "ns-alpha", v0.Str())
	require.Equal(t, "ns-beta", v1.Str())
}

func TestPartitionData_NoSplitWithoutTopicFromAttribute(t *testing.T) {
	cfg := Config{} // no TopicFromAttribute, no partitioning
	e := &kafkaMetricsMessenger{config: cfg}

	md := pmetric.NewMetrics()
	md.ResourceMetrics().AppendEmpty()
	md.ResourceMetrics().AppendEmpty()

	var count int
	for range e.partitionData(md) {
		count++
	}
	require.Equal(t, 1, count, "should yield entire batch as one chunk")
}

func TestMetricsPusher_topicFromAttribute_multiResource(t *testing.T) {
	// Two resources, each targeting a different topic via the same attribute key.
	topicAttr := "target.topic"
	topicA := "topic-alpha"
	topicB := "topic-beta"

	input := pmetric.NewMetrics()
	rm1 := input.ResourceMetrics().AppendEmpty()
	rm1.Resource().Attributes().PutStr(topicAttr, topicA)
	rm1.ScopeMetrics().AppendEmpty().Metrics().AppendEmpty().SetName("metric.a")

	rm2 := input.ResourceMetrics().AppendEmpty()
	rm2.Resource().Attributes().PutStr(topicAttr, topicB)
	rm2.ScopeMetrics().AppendEmpty().Metrics().AppendEmpty().SetName("metric.b")

	config := createDefaultConfig().(*Config)
	config.TopicFromAttribute = topicAttr
	// No PartitionMetricsByResourceAttributes -- this is the bug scenario.

	exp, fakeCluster := newKgoMockMetricsExporter(t, *config,
		componenttest.NewNopHost(), topicA, topicB)
	defer fakeCluster.Close()

	err := exp.exportData(t.Context(), input)
	require.NoError(t, err)

	// Fetch from topicA only -- it always has records regardless of fix state.
	// Fetching from topicB before the fix would hang (no records there).
	records := fetchKgoRecords(t, fakeCluster.ListenAddrs(), topicA, 1)
	require.Len(t, records, 1, "expected exactly 1 record on %s", topicA)

	// Deserialize the record and check how many resources it contains.
	md, err := (&pmetric.ProtoUnmarshaler{}).UnmarshalMetrics(records[0].Value)
	require.NoError(t, err)

	// Before fix: ResourceMetrics().Len() == 2 (both resources in one record).
	// After fix:  ResourceMetrics().Len() == 1 (only topicA's resource).
	require.Equal(t, 1, md.ResourceMetrics().Len(),
		"bug: record on %s contains %d resources (expected 1 after split)",
		topicA, md.ResourceMetrics().Len())

	// Verify the surviving resource has the correct attribute value.
	val, ok := md.ResourceMetrics().At(0).Resource().Attributes().Get(topicAttr)
	require.True(t, ok, "resource must have attribute %q", topicAttr)
	require.Equal(t, topicA, val.Str(),
		"resource on %s must have attribute value %q", topicA, topicA)
}

func TestKafkaExporter_ComponentStatus(t *testing.T) {
	t.Run("when status is OK", func(t *testing.T) {
		statusChan := make(chan *componentstatus.Event, 3)
		reporter := &testStatusReporter{statusChan: statusChan}

		config := createDefaultConfig().(*Config)

		exp, fakeCluster := newKgoMockLogsExporter(t, *config, reporter, config.Logs.Topic)
		t.Cleanup(func() { fakeCluster.Close() })

		logs := testdata.GenerateLogs(1)
		require.NoError(t, exp.exportData(t.Context(), logs))

		select {
		case event := <-statusChan:
			assert.NoError(t, event.Err())
			assert.Equal(t, componentstatus.StatusOK, event.Status())
		default:
			require.Fail(t, "successful export should report StatusOK")
		}
	})

	t.Run("when status is RecoverablError", func(t *testing.T) {
		statusChan := make(chan *componentstatus.Event, 2)
		reporter := &testStatusReporter{statusChan: statusChan}

		config := createDefaultConfig().(*Config)

		exp, fakeCluster := newKgoMockLogsExporter(t, *config, reporter, config.Logs.Topic)
		fakeCluster.Close()

		logs := testdata.GenerateLogs(1)

		go func() {
			// exportData will block due to the cluster being unavailable.
			// It will unblock when the test completes.
			_ = exp.exportData(t.Context(), logs)
		}()

		select {
		case event := <-statusChan:
			assert.Error(t, event.Err())
			assert.Equal(t, componentstatus.StatusRecoverableError, event.Status())
		case <-time.After(2 * time.Minute):
			require.Fail(t, "export should report recoverable error")
		}
	})
}

type testStatusReporter struct {
	statusChan chan *componentstatus.Event
}

func (tsr *testStatusReporter) Report(event *componentstatus.Event) {
	tsr.statusChan <- event
}

func (*testStatusReporter) GetExtensions() map[component.ID]component.Component {
	return make(map[component.ID]component.Component)
}

type extensionsHost map[component.ID]component.Component

func (m extensionsHost) GetExtensions() map[component.ID]component.Component {
	return m
}

type ptraceMarshalerFuncExtension func(ptrace.Traces) ([]byte, error)

func (f ptraceMarshalerFuncExtension) MarshalTraces(td ptrace.Traces) ([]byte, error) {
	return f(td)
}

func (ptraceMarshalerFuncExtension) Start(context.Context, component.Host) error {
	return nil
}

func (ptraceMarshalerFuncExtension) Shutdown(context.Context) error {
	return nil
}

type pmetricMarshalerFuncExtension func(pmetric.Metrics) ([]byte, error)

func (f pmetricMarshalerFuncExtension) MarshalMetrics(td pmetric.Metrics) ([]byte, error) {
	return f(td)
}

func (pmetricMarshalerFuncExtension) Start(context.Context, component.Host) error {
	return nil
}

func (pmetricMarshalerFuncExtension) Shutdown(context.Context) error {
	return nil
}

type plogMarshalerFuncExtension func(plog.Logs) ([]byte, error)

func (f plogMarshalerFuncExtension) MarshalLogs(td plog.Logs) ([]byte, error) {
	return f(td)
}

func (plogMarshalerFuncExtension) Start(context.Context, component.Host) error {
	return nil
}

func (plogMarshalerFuncExtension) Shutdown(context.Context) error {
	return nil
}

type pprofileMarshalerFuncExtension func(pprofile.Profiles) ([]byte, error)

func (f pprofileMarshalerFuncExtension) MarshalProfiles(td pprofile.Profiles) ([]byte, error) {
	return f(td)
}

func (pprofileMarshalerFuncExtension) Start(context.Context, component.Host) error {
	return nil
}

func (pprofileMarshalerFuncExtension) Shutdown(context.Context) error {
	return nil
}

func newKgoMockLogsExporter(t *testing.T, cfg Config, host component.Host, topics ...string) (*kafkaExporter[plog.Logs], *kfake.Cluster) {
	exp := newLogsExporter(cfg, exportertest.NewNopSettings(metadata.Type))
	cluster := configureExporter(t, exp, cfg, host, topics...)
	return exp, cluster
}

func newKgoMockTracesExporter(t *testing.T, cfg Config, host component.Host, topics ...string) (*kafkaExporter[ptrace.Traces], *kfake.Cluster) {
	exp := newTracesExporter(cfg, exportertest.NewNopSettings(metadata.Type))
	cluster := configureExporter(t, exp, cfg, host, topics...)
	return exp, cluster
}

func newKgoMockMetricsExporter(t *testing.T, cfg Config, host component.Host, topics ...string) (*kafkaExporter[pmetric.Metrics], *kfake.Cluster) {
	exp := newMetricsExporter(cfg, exportertest.NewNopSettings(metadata.Type))
	cluster := configureExporter(t, exp, cfg, host, topics...)
	return exp, cluster
}

func newKgoMockProfilesExporter(t *testing.T, cfg Config, host component.Host, topics ...string) (*kafkaExporter[pprofile.Profiles], *kfake.Cluster) {
	exp := newProfilesExporter(cfg, exportertest.NewNopSettings(metadata.Type))
	cluster := configureExporter(t, exp, cfg, host, topics...)
	return exp, cluster
}

func configureExporter[T any](tb testing.TB,
	exp *kafkaExporter[T], cfg Config, host component.Host, topics ...string,
) *kfake.Cluster {
	cluster, kcfg := kafkatest.NewCluster(tb, kfake.SeedTopics(1, topics...))

	// Create a kgo.Client using the broker addresses from the fake cluster.
	partitioner, err := buildPartitioner(cfg.RecordPartitioner, host)
	require.NoError(tb, err)
	if cfg.PartitionAwareBatching.Enabled {
		exp.partitioner = newPartitionAwarePartitioner(
			partitioner,
			cfg.PartitionAwareBatching.TopicCacheSize,
		)
		partitioner = exp.partitioner
	}
	kgoClientOpts := []kgo.Opt{
		kgo.SeedBrokers(kcfg.Brokers...),
		kgo.ClientID(cfg.ClientConfig.ClientID),
		kgo.WithHooks(kafkaclient.NewStatusReporter(host)),
		kgo.RecordPartitioner(partitioner),
	}

	client, err := kafka.NewFranzSyncProducer(tb.Context(), host, kcfg,
		cfg.Producer, 1*time.Second, zap.NewNop(), kgoClientOpts...)
	require.NoError(tb, err, "failed to create kgo.Client with fake cluster addresses")

	messenger, err := exp.newMessenger(host) // messenger implements Marshaler[pmetric.Metrics]
	require.NoError(tb, err, "failed to create messenger for metrics")

	exp.messenger = messenger
	exp.producer = kafkaclient.NewFranzSyncProducer(
		client,
		exp.cfg.IncludeMetadataKeys,
		exp.cfg.RecordHeaders,
		exp.cfg.Producer.MaxMessageBytes,
		nil,
	)

	tb.Cleanup(func() { client.Close() })
	return cluster
}

// fetchKgoRecords polls a franz-go topic and returns records produced to that topic.
// maxRecords specifies the maximum number of records to fetch.
func fetchKgoRecords(tb testing.TB, brokers []string, topic string, maxRecords int) []*kgo.Record {
	clientOpts := []kgo.Opt{
		kgo.SeedBrokers(brokers...),
		kgo.ConsumeTopics(topic),
		kgo.ConsumerGroup("group-id" + topic),
	}
	consumerClient, err := kgo.NewClient(clientOpts...)
	require.NoError(tb, err, "failed to create kgo consumer client")
	defer consumerClient.Close()

	var records []*kgo.Record
	fetches := consumerClient.PollRecords(tb.Context(), maxRecords)
	require.NoError(tb, fetches.Err(), "error polling records")
	fetches.EachRecord(func(r *kgo.Record) {
		records = append(records, r)
	})
	return records
}

const (
	topicAttr          = "kafka.topic"
	topicAcked         = "acked"
	topicPermanent     = "permanent"
	topicRetryable     = "retryable"
	partialAttemptTime = 300 * time.Millisecond
)

// partialFailures decides produce outcomes for the partial retry tests.
// Until armed it accepts everything, which lets a test warm the exporter up.
// Once armed it rejects topicPermanent with MESSAGE_TOO_LARGE, and
// topicRetryable with NOT_ENOUGH_REPLICAS until the first exporter attempt
// has timed out.
type partialFailures struct {
	mu    sync.Mutex
	armed bool
	first time.Time
	*fakeProduce
}

func newPartialFailures(tb testing.TB, cluster *kfake.Cluster) *partialFailures {
	p := &partialFailures{}
	p.fakeProduce = installFakeProduce(tb, cluster, p.errorCode)
	return p
}

func (p *partialFailures) errorCode(topic string, _ int32) int16 {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.armed {
		return 0
	}
	if p.first.IsZero() {
		p.first = time.Now()
	}
	switch {
	case topic == topicPermanent:
		return kerr.MessageTooLarge.Code
	case topic == topicRetryable && time.Since(p.first) < 2*partialAttemptTime:
		return kerr.NotEnoughReplicas.Code
	}
	return 0
}

// arm starts injecting failures and forgets the records accepted so far.
func (p *partialFailures) arm() {
	p.mu.Lock()
	p.armed = true
	p.mu.Unlock()
	p.reset()
}

// startPartialExporter builds an exporter through the factory, with retries
// on, no sending queue, and a short per-attempt timeout, against a kfake
// cluster whose produce outcomes are controlled by partialFailures.
func startPartialExporter[E interface {
	Start(context.Context, component.Host) error
	Shutdown(context.Context) error
}](t *testing.T, configure func(*Config), create func(context.Context, exporter.Settings, *Config) (E, error)) (E, *partialFailures) {
	return startPartialExporterWith(t, exportertest.NewNopSettings(metadata.Type), configure, create)
}

func startPartialExporterWith[E interface {
	Start(context.Context, component.Host) error
	Shutdown(context.Context) error
}](t *testing.T, set exporter.Settings, configure func(*Config), create func(context.Context, exporter.Settings, *Config) (E, error)) (E, *partialFailures) {
	cluster, clientCfg := kafkatest.NewCluster(t, kfake.SeedTopics(1, topicAcked, topicPermanent, topicRetryable))
	failures := newPartialFailures(t, cluster)

	cfg := createDefaultConfig().(*Config)
	cfg.ClientConfig = clientCfg
	cfg.TopicFromAttribute = topicAttr
	cfg.QueueBatchConfig = configoptional.None[exporterhelper.QueueBatchConfig]()
	cfg.TimeoutSettings.Timeout = partialAttemptTime
	cfg.BackOffConfig.InitialInterval = 10 * time.Millisecond
	cfg.BackOffConfig.MaxInterval = 50 * time.Millisecond
	cfg.BackOffConfig.MaxElapsedTime = 30 * time.Second
	configure(cfg)

	exp, err := create(t.Context(), set, cfg)
	require.NoError(t, err)
	require.NoError(t, exp.Start(t.Context(), componenttest.NewNopHost()))
	t.Cleanup(func() { assert.NoError(t, exp.Shutdown(context.WithoutCancel(t.Context()))) })
	return exp, failures
}

// partialLogs returns one log record per topic, routed by topicAttr.
func partialLogs(topics ...string) plog.Logs {
	ld := plog.NewLogs()
	for _, topic := range topics {
		rl := ld.ResourceLogs().AppendEmpty()
		rl.Resource().Attributes().PutStr(topicAttr, topic)
		rl.ScopeLogs().AppendEmpty().LogRecords().AppendEmpty().Body().SetStr("body-" + topic)
	}
	return ld
}

// enablePartitionAware turns on partition-aware batching, which needs the
// sticky key partitioner and a partition_* option per signal.
func enablePartitionAware(cfg *Config) {
	cfg.PartitionAwareBatching.Enabled = true
	cfg.RecordPartitioner = RecordPartitionerConfig{StickyKey: &StickyKeyPartitionerConfig{Hasher: HasherSaramaCompat}}
	cfg.PartitionLogsByResourceAttributes = true
	cfg.PartitionMetricsByResourceAttributes = true
	cfg.PartitionTracesByID = true
}

// TestPartialRetry_ExactlyOnce sends one request whose three records go to
// three topics: one is acknowledged, one fails permanently and one fails with
// a retryable error during the first attempt. The acknowledged record must
// not be sent again and the retryable one must be delivered exactly once.
// The permanent one is retried with it and never accepted, so once it is the
// only failure left the caller gets a permanent error and the loss is
// visible.
//
// The partition-aware modes first send the same data once unarmed, so the
// exporter learns the partition counts and batches by partition.
//
// Each case takes about 5s: after a retryable produce error franz-go waits
// for its minimum metadata age before producing to that partition again, and
// the exporter does not expose that setting. The signal cases run in
// parallel; the feature gate is read when each exporter is created and is
// only restored after all of them finish.
func TestPartialRetry_ExactlyOnce(t *testing.T) {
	want := map[string]int{topicAcked: 1, topicRetryable: 1}
	topics := []string{topicAcked, topicPermanent, topicRetryable}
	modes := []struct {
		name           string
		requestType    bool
		partitionAware bool
	}{
		{name: "pdata"},
		{name: "request_type", requestType: true},
		{name: "pdata_partition_aware", partitionAware: true},
		{name: "request_type_partition_aware", requestType: true, partitionAware: true},
	}
	for _, mode := range modes {
		t.Run(mode.name, func(t *testing.T) {
			setUseRequestTypeFeatureGate(t, mode.requestType)
			factory := NewFactory()
			configure := func(cfg *Config) {
				if mode.partitionAware {
					enablePartitionAware(cfg)
				}
			}
			warmUp := func(rec *partialFailures, consume func() error) {
				if mode.partitionAware {
					require.NoError(t, consume())
				}
				rec.arm()
			}

			t.Run("logs", func(t *testing.T) {
				t.Parallel()
				exp, rec := startPartialExporter(t, configure, func(ctx context.Context, set exporter.Settings, cfg *Config) (exporter.Logs, error) {
					return factory.CreateLogs(ctx, set, cfg)
				})
				ld := partialLogs(topics...)
				warmUp(rec, func() error { return exp.ConsumeLogs(t.Context(), ld) })
				requirePermanent(t, exp.ConsumeLogs(t.Context(), ld))
				assert.Equal(t, want, rec.counts())
			})
			t.Run("traces", func(t *testing.T) {
				t.Parallel()
				exp, rec := startPartialExporter(t, configure, func(ctx context.Context, set exporter.Settings, cfg *Config) (exporter.Traces, error) {
					return factory.CreateTraces(ctx, set, cfg)
				})
				td := ptrace.NewTraces()
				for i, topic := range topics {
					rs := td.ResourceSpans().AppendEmpty()
					rs.Resource().Attributes().PutStr(topicAttr, topic)
					sp := rs.ScopeSpans().AppendEmpty().Spans().AppendEmpty()
					sp.SetName(topic)
					sp.SetTraceID(pcommon.TraceID{byte(i + 1)})
				}
				warmUp(rec, func() error { return exp.ConsumeTraces(t.Context(), td) })
				requirePermanent(t, exp.ConsumeTraces(t.Context(), td))
				assert.Equal(t, want, rec.counts())
			})
			t.Run("metrics", func(t *testing.T) {
				t.Parallel()
				exp, rec := startPartialExporter(t, configure, func(ctx context.Context, set exporter.Settings, cfg *Config) (exporter.Metrics, error) {
					return factory.CreateMetrics(ctx, set, cfg)
				})
				md := pmetric.NewMetrics()
				for _, topic := range topics {
					rm := md.ResourceMetrics().AppendEmpty()
					rm.Resource().Attributes().PutStr(topicAttr, topic)
					m := rm.ScopeMetrics().AppendEmpty().Metrics().AppendEmpty()
					m.SetName(topic)
					m.SetEmptyGauge().DataPoints().AppendEmpty().SetIntValue(1)
				}
				warmUp(rec, func() error { return exp.ConsumeMetrics(t.Context(), md) })
				requirePermanent(t, exp.ConsumeMetrics(t.Context(), md))
				assert.Equal(t, want, rec.counts())
			})
			if mode.partitionAware {
				return // profiles do not support partition-aware batching
			}
			t.Run("profiles", func(t *testing.T) {
				t.Parallel()
				exp, rec := startPartialExporter(t, configure, func(ctx context.Context, set exporter.Settings, cfg *Config) (xexporter.Profiles, error) {
					return factory.(xexporter.Factory).CreateProfiles(ctx, set, cfg)
				})
				pd := pprofile.NewProfiles()
				for _, topic := range topics {
					rp := pd.ResourceProfiles().AppendEmpty()
					rp.Resource().Attributes().PutStr(topicAttr, topic)
					rp.ScopeProfiles().AppendEmpty().Profiles().AppendEmpty()
				}
				warmUp(rec, func() error { return exp.ConsumeProfiles(t.Context(), pd) })
				requirePermanent(t, exp.ConsumeProfiles(t.Context(), pd))
				assert.Equal(t, want, rec.counts())
			})
		})
	}
}

// TestPartialRetry_PartitionAwareGroupedRetry checks that a failed partition
// group is rebuilt and retried as one record, and that the other partition's
// record is not resent. Eight resources on a two-partition topic must be
// grouped into fewer records, which only the partition-aware path does.
func TestPartialRetry_PartitionAwareGroupedRetry(t *testing.T) {
	setUseRequestTypeFeatureGate(t, false)
	const topic = "grouped"
	cluster, clientCfg := kafkatest.NewCluster(t, kfake.SeedTopics(2, topic))
	var (
		mu         sync.Mutex
		failing    = int32(-1)
		firstArmed time.Time
	)
	fp := installFakeProduce(t, cluster, func(_ string, partition int32) int16 {
		mu.Lock()
		defer mu.Unlock()
		if partition != failing {
			return 0
		}
		if firstArmed.IsZero() {
			firstArmed = time.Now()
		}
		if time.Since(firstArmed) < 2*partialAttemptTime {
			return kerr.NotEnoughReplicas.Code
		}
		return 0
	})

	cfg := createDefaultConfig().(*Config)
	cfg.ClientConfig = clientCfg
	cfg.Logs.Topic = topic
	cfg.QueueBatchConfig = configoptional.None[exporterhelper.QueueBatchConfig]()
	cfg.TimeoutSettings.Timeout = partialAttemptTime
	cfg.BackOffConfig.InitialInterval = 10 * time.Millisecond
	cfg.BackOffConfig.MaxInterval = 50 * time.Millisecond
	cfg.BackOffConfig.MaxElapsedTime = 30 * time.Second
	enablePartitionAware(cfg)
	exp, err := NewFactory().CreateLogs(t.Context(), exportertest.NewNopSettings(metadata.Type), cfg)
	require.NoError(t, err)
	require.NoError(t, exp.Start(t.Context(), componenttest.NewNopHost()))
	t.Cleanup(func() { assert.NoError(t, exp.Shutdown(context.WithoutCancel(t.Context()))) })

	const items = 8
	ld := plog.NewLogs()
	for i := range items {
		rl := ld.ResourceLogs().AppendEmpty()
		rl.Resource().Attributes().PutInt("item", int64(i))
		rl.ScopeLogs().AppendEmpty().LogRecords().AppendEmpty().Body().SetStr(fmt.Sprintf("body-%d", i))
	}
	bodiesIn := func(value []byte) (bodies []string) {
		for i := range items {
			if body := fmt.Sprintf("body-%d", i); bytes.Contains(value, []byte(body)) {
				bodies = append(bodies, body)
			}
		}
		return bodies
	}

	// The first export learns the partition counts. The second shows how the
	// items are grouped.
	require.NoError(t, exp.ConsumeLogs(t.Context(), ld))
	fp.reset()
	require.NoError(t, exp.ConsumeLogs(t.Context(), ld))
	require.Less(t, fp.counts()[topic], items, "items were not grouped by partition")
	groups := map[int32][]string{}
	for _, partition := range []int32{0, 1} {
		values := fp.partitionValues(topic, partition)
		require.Len(t, values, 1, "partition %d", partition)
		groups[partition] = bodiesIn(values[0])
	}
	failed, acked := int32(0), int32(1)
	if len(groups[1]) > len(groups[0]) {
		failed, acked = 1, 0
	}
	require.Greater(t, len(groups[failed]), 1, "the failing group must hold several items")

	fp.reset()
	mu.Lock()
	failing = failed
	mu.Unlock()
	require.NoError(t, exp.ConsumeLogs(t.Context(), ld))

	assert.Len(t, fp.partitionValues(topic, acked), 1, "the acknowledged partition was resent")
	retried := fp.partitionValues(topic, failed)
	require.Len(t, retried, 1, "the failed group must be retried as one record")
	assert.ElementsMatch(t, groups[failed], bodiesIn(retried[0]))
}

// TestPartialRetry_RetriesDisabled checks that without retry_on_failure a
// batch with a permanent failure stays permanent, as before partial retries,
// so the caller does not resend records the broker already acknowledged. A
// batch with only retryable failures stays retryable.
func TestPartialRetry_RetriesDisabled(t *testing.T) {
	for _, requestType := range []bool{false, true} {
		t.Run(fmt.Sprintf("request_type=%v", requestType), func(t *testing.T) {
			setUseRequestTypeFeatureGate(t, requestType)
			for _, tc := range []struct {
				topics        []string
				wantPermanent bool
			}{
				{topics: []string{topicAcked, topicPermanent, topicRetryable}, wantPermanent: true},
				{topics: []string{topicAcked, topicRetryable}, wantPermanent: false},
			} {
				t.Run(fmt.Sprintf("permanent=%v", tc.wantPermanent), func(t *testing.T) {
					t.Parallel()
					exp, failures := startPartialExporter(t, func(cfg *Config) { cfg.BackOffConfig.Enabled = false },
						func(ctx context.Context, set exporter.Settings, cfg *Config) (exporter.Logs, error) {
							return NewFactory().CreateLogs(ctx, set, cfg)
						})
					failures.arm()
					err := exp.ConsumeLogs(t.Context(), partialLogs(tc.topics...))
					require.Error(t, err)
					assert.Equal(t, tc.wantPermanent, consumererror.IsPermanent(err), "topics %v", tc.topics)
					// Nothing retries, so the failed data must not be copied.
					var narrowed consumererror.Logs
					assert.NotErrorAs(t, err, &narrowed, "narrowed without a retry")
				})
			}
		})
	}
}

// TestPartialRetry_FinalResultAndExporterMetrics checks what a caller and
// exporterhelper see when one record of a batch can never be written while
// the others are delivered after a retry. The caller gets a permanent error.
// Exporterhelper counts a request as all sent or all failed, so the whole
// batch is counted as failed, as it is when every record fails.
func TestPartialRetry_FinalResultAndExporterMetrics(t *testing.T) {
	setUseRequestTypeFeatureGate(t, false)
	tel := componenttest.NewTelemetry()
	t.Cleanup(func() { require.NoError(t, tel.Shutdown(context.WithoutCancel(t.Context()))) })
	set := exportertest.NewNopSettings(metadata.Type)
	set.TelemetrySettings = tel.NewTelemetrySettings()

	exp, failures := startPartialExporterWith(t, set, func(*Config) {}, func(ctx context.Context, set exporter.Settings, cfg *Config) (exporter.Logs, error) {
		return NewFactory().CreateLogs(ctx, set, cfg)
	})
	failures.arm()
	requirePermanent(t, exp.ConsumeLogs(t.Context(), partialLogs(topicAcked, topicPermanent, topicRetryable)))
	assert.Equal(t, map[string]int{topicAcked: 1, topicRetryable: 1}, failures.counts())

	assert.Equal(t, int64(3), sumCounter(t, tel, "otelcol_exporter_send_failed_log_records", nil))
	assert.Equal(t, int64(0), sumCounter(t, tel, "otelcol_exporter_sent_log_records", nil))
	assert.Positive(t, sumCounter(t, tel, "otelcol_kafka_exporter_records", map[string]string{
		"topic": topicPermanent, "outcome": "failure",
	}))
}

// TestPartialRetry_ProfilesWithDictionary checks that profiles routed by
// topic_from_attribute keep the dictionary their attributes reference, so a
// partial failure retries only the failed units and every record carries
// resolvable attributes.
func TestPartialRetry_ProfilesWithDictionary(t *testing.T) {
	setUseRequestTypeFeatureGate(t, false)
	exp, failures := startPartialExporter(t, func(*Config) {}, func(ctx context.Context, set exporter.Settings, cfg *Config) (xexporter.Profiles, error) {
		return NewFactory().(xexporter.Factory).CreateProfiles(ctx, set, cfg)
	})
	pd := pprofile.NewProfiles()
	dict := pd.Dictionary()
	dict.StringTable().Append("", "profile.key")
	// Link index 0 means no link, so the samples refer to index 1.
	traceID := pcommon.TraceID{1, 2, 3}
	dict.LinkTable().AppendEmpty()
	dict.LinkTable().AppendEmpty().SetTraceID(traceID)
	topics := []string{topicAcked, topicPermanent, topicRetryable}
	for i, topic := range topics {
		attr := dict.AttributeTable().AppendEmpty()
		attr.SetKeyStrindex(1)
		attr.Value().SetStr(topic)
		rp := pd.ResourceProfiles().AppendEmpty()
		rp.Resource().Attributes().PutStr(topicAttr, topic)
		profile := rp.ScopeProfiles().AppendEmpty().Profiles().AppendEmpty()
		profile.AttributeIndices().Append(int32(i))
		profile.Samples().AppendEmpty().SetLinkIndex(1)
	}

	failures.arm()
	requirePermanent(t, exp.ConsumeProfiles(t.Context(), pd))
	assert.Equal(t, map[string]int{topicAcked: 1, topicRetryable: 1}, failures.counts())

	var u pprofile.ProtoUnmarshaler
	for _, topic := range []string{topicAcked, topicRetryable} {
		got, err := u.UnmarshalProfiles(failures.values(topic)[0])
		require.NoError(t, err)
		profile := got.ResourceProfiles().At(0).ScopeProfiles().At(0).Profiles().At(0)
		require.Equal(t, 1, profile.AttributeIndices().Len())
		gotDict := got.Dictionary()
		attr := gotDict.AttributeTable().At(int(profile.AttributeIndices().At(0)))
		assert.Equal(t, "profile.key", gotDict.StringTable().At(int(attr.KeyStrindex())))
		assert.Equal(t, topic, attr.Value().Str())
		link := profile.Samples().At(0).LinkIndex()
		require.Positive(t, link, "the sample lost its link")
		assert.Equal(t, traceID, gotDict.LinkTable().At(int(link)).TraceID())
	}
}

// TestPartialRetry_InFlightTimeoutNoDuplicate holds the broker's first
// produce response past the attempt timeout and then writes the records.
// With required_acks all the producer is idempotent and keeps a batch whose
// outcome is unknown until it knows, so no record is produced twice.
func TestPartialRetry_InFlightTimeoutNoDuplicate(t *testing.T) {
	for _, requestType := range []bool{false, true} {
		t.Run(fmt.Sprintf("request_type=%v", requestType), func(t *testing.T) {
			setUseRequestTypeFeatureGate(t, requestType)
			cluster, clientCfg := kafkatest.NewCluster(t, kfake.SeedTopics(1, topicAcked, topicRetryable))
			var once sync.Once
			fp := installFakeProduce(t, cluster, func(string, int32) int16 {
				once.Do(func() { time.Sleep(3 * partialAttemptTime) })
				return 0
			})

			cfg := createDefaultConfig().(*Config)
			cfg.ClientConfig = clientCfg
			cfg.TopicFromAttribute = topicAttr
			cfg.Producer.RequiredAcks = configkafka.WaitForAll
			cfg.QueueBatchConfig = configoptional.None[exporterhelper.QueueBatchConfig]()
			cfg.TimeoutSettings.Timeout = partialAttemptTime
			cfg.BackOffConfig.InitialInterval = 10 * time.Millisecond
			exp, err := NewFactory().CreateLogs(t.Context(), exportertest.NewNopSettings(metadata.Type), cfg)
			require.NoError(t, err)
			require.NoError(t, exp.Start(t.Context(), componenttest.NewNopHost()))
			t.Cleanup(func() { assert.NoError(t, exp.Shutdown(context.WithoutCancel(t.Context()))) })

			require.NoError(t, exp.ConsumeLogs(t.Context(), partialLogs(topicAcked, topicRetryable)))
			assert.Equal(t, map[string]int{topicAcked: 1, topicRetryable: 1}, fp.counts())
		})
	}
}

func requirePermanent(t *testing.T, err error) {
	t.Helper()
	require.Error(t, err)
	require.True(t, consumererror.IsPermanent(err), "expected a permanent error, got %v", err)
}

// sumCounter adds the data points of an int64 sum metric whose attributes
// include every key and value in attrs.
func sumCounter(t *testing.T, tel *componenttest.Telemetry, name string, attrs map[string]string) int64 {
	t.Helper()
	m, err := tel.GetMetric(name)
	require.NoError(t, err)
	var total int64
	for _, dp := range m.Data.(metricdata.Sum[int64]).DataPoints {
		match := true
		for k, v := range attrs {
			got, ok := dp.Attributes.Value(attribute.Key(k))
			match = match && ok && got.AsString() == v
		}
		if match {
			total += dp.Value
		}
	}
	return total
}

// fakeProduce answers every produce request to a kfake cluster. errorCode
// returns the Kafka error code for a topic and partition, 0 to accept its
// records, and is called once per topic and partition of each request.
// Accepted record values are kept per topic and partition.
type fakeProduce struct {
	mu       sync.Mutex
	accepted map[topicPartition][][]byte
}

type topicPartition struct {
	topic     string
	partition int32
}

func installFakeProduce(tb testing.TB, cluster *kfake.Cluster, errorCode func(topic string, partition int32) int16) *fakeProduce {
	fp := &fakeProduce{accepted: map[topicPartition][][]byte{}}
	cluster.ControlKey(int16(kmsg.Produce), func(kreq kmsg.Request) (kmsg.Response, error, bool) {
		cluster.KeepControl()
		fp.mu.Lock()
		defer fp.mu.Unlock()
		req := kreq.(*kmsg.ProduceRequest)
		resp := req.ResponseKind().(*kmsg.ProduceResponse)
		for _, rt := range req.Topics {
			st := kmsg.NewProduceResponseTopic()
			st.Topic = rt.Topic
			for _, rp := range rt.Partitions {
				sp := kmsg.NewProduceResponseTopicPartition()
				sp.Partition = rp.Partition
				sp.ErrorCode = errorCode(rt.Topic, rp.Partition)
				if sp.ErrorCode == 0 {
					tp := topicPartition{rt.Topic, rp.Partition}
					fp.accepted[tp] = append(fp.accepted[tp], batchValues(tb, rp.Records)...)
				}
				st.Partitions = append(st.Partitions, sp)
			}
			resp.Topics = append(resp.Topics, st)
		}
		return resp, nil, true
	})
	return fp
}

// reset forgets the records accepted so far.
func (fp *fakeProduce) reset() {
	fp.mu.Lock()
	defer fp.mu.Unlock()
	clear(fp.accepted)
}

// counts returns how many records were accepted per topic.
func (fp *fakeProduce) counts() map[string]int {
	fp.mu.Lock()
	defer fp.mu.Unlock()
	out := map[string]int{}
	for tp, values := range fp.accepted {
		out[tp.topic] += len(values)
	}
	return out
}

// values returns the values of the records accepted for topic.
func (fp *fakeProduce) values(topic string) [][]byte {
	fp.mu.Lock()
	defer fp.mu.Unlock()
	var out [][]byte
	for tp, values := range fp.accepted {
		if tp.topic == topic {
			out = append(out, values...)
		}
	}
	return out
}

// partitionValues returns the values of the records accepted for one
// partition of topic.
func (fp *fakeProduce) partitionValues(topic string, partition int32) [][]byte {
	fp.mu.Lock()
	defer fp.mu.Unlock()
	return fp.accepted[topicPartition{topic, partition}]
}

// batchValues returns the record values of an uncompressed record batch.
func batchValues(tb testing.TB, raw []byte) [][]byte {
	var batch kmsg.RecordBatch
	require.NoError(tb, batch.ReadFrom(raw))
	var values [][]byte
	b := batch.Records
	for range batch.NumRecords {
		length, n := binary.Varint(b)
		require.Positive(tb, n)
		var rec kmsg.Record
		require.NoError(tb, rec.ReadFrom(b[:n+int(length)]))
		values = append(values, rec.Value)
		b = b[n+int(length):]
	}
	return values
}
