// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package kafkaexporter

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kfake"
	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/kmsg"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/config/configoptional"
	"go.opentelemetry.io/collector/consumer/consumererror"
	"go.opentelemetry.io/collector/exporter/exporterhelper"
	"go.opentelemetry.io/collector/exporter/exporterhelper/xexporterhelper"
	"go.opentelemetry.io/collector/exporter/exportertest"
	"go.opentelemetry.io/collector/exporter/xexporter"
	"go.opentelemetry.io/collector/featuregate"
	"go.opentelemetry.io/collector/pdata/testdata"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/kafkaexporter/internal/kafkaclient"
	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/kafkaexporter/internal/kafkarequest"
	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/kafkaexporter/internal/metadata"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/kafka/kafkatest"
)

// setUseRequestTypeFeatureGate toggles the exporter.kafka.useRequestType gate
// for the duration of the test, restoring its previous value on cleanup.
func setUseRequestTypeFeatureGate(tb testing.TB, enabled bool) {
	prev := metadata.ExporterKafkaUseRequestTypeFeatureGate.IsEnabled()
	require.NoError(tb, featuregate.GlobalRegistry().Set(metadata.ExporterKafkaUseRequestTypeFeatureGate.ID(), enabled))
	tb.Cleanup(func() {
		require.NoError(tb, featuregate.GlobalRegistry().Set(metadata.ExporterKafkaUseRequestTypeFeatureGate.ID(), prev))
	})
}

func TestRequestRoundTrip_Traces(t *testing.T) {
	config := createDefaultConfig().(*Config)
	exp, cluster := newKgoMockTracesExporter(t, *config, componenttest.NewNopHost(), config.Traces.Topic)

	req, err := newRequestConverter(exp)(t.Context(), testdata.GenerateTraces(2))
	require.NoError(t, err)
	require.NoError(t, newRequestPusher(exp)(t.Context(), req))

	records := fetchKgoRecords(t, cluster.ListenAddrs(), config.Traces.Topic, 1)
	require.Len(t, records, 1)
	assert.NotEmpty(t, records[0].Value)
}

func TestRequestRoundTrip_Logs(t *testing.T) {
	config := createDefaultConfig().(*Config)
	exp, cluster := newKgoMockLogsExporter(t, *config, componenttest.NewNopHost(), config.Logs.Topic)

	req, err := newRequestConverter(exp)(t.Context(), testdata.GenerateLogs(2))
	require.NoError(t, err)
	require.NoError(t, newRequestPusher(exp)(t.Context(), req))

	records := fetchKgoRecords(t, cluster.ListenAddrs(), config.Logs.Topic, 1)
	require.Len(t, records, 1)
	assert.NotEmpty(t, records[0].Value)
}

func TestRequestRoundTrip_Metrics(t *testing.T) {
	config := createDefaultConfig().(*Config)
	exp, cluster := newKgoMockMetricsExporter(t, *config, componenttest.NewNopHost(), config.Metrics.Topic)

	req, err := newRequestConverter(exp)(t.Context(), testdata.GenerateMetrics(2))
	require.NoError(t, err)
	require.NoError(t, newRequestPusher(exp)(t.Context(), req))

	records := fetchKgoRecords(t, cluster.ListenAddrs(), config.Metrics.Topic, 1)
	require.Len(t, records, 1)
	assert.NotEmpty(t, records[0].Value)
}

func TestRequestRoundTrip_Profiles(t *testing.T) {
	config := createDefaultConfig().(*Config)
	exp, cluster := newKgoMockProfilesExporter(t, *config, componenttest.NewNopHost(), config.Profiles.Topic)

	req, err := newRequestConverter(exp)(t.Context(), testdata.GenerateProfiles(2))
	require.NoError(t, err)
	require.NoError(t, newRequestPusher(exp)(t.Context(), req))

	records := fetchKgoRecords(t, cluster.ListenAddrs(), config.Profiles.Topic, 1)
	require.Len(t, records, 1)
	assert.NotEmpty(t, records[0].Value)
}

func TestRequestPusher_MixedFailuresRetryOnlyRetriableRecords(t *testing.T) {
	exp, cluster := newMixedFailureLogsExporter(t)
	defer cluster.Close()

	req, err := newRequestConverter(exp)(t.Context(), mixedFailureLogs())
	require.NoError(t, err)
	require.Equal(t, 4, req.ItemsCount())

	err = newRequestPusher(exp)(t.Context(), req)
	require.ErrorIs(t, err, kerr.MessageTooLarge)
	require.ErrorIs(t, err, kerr.UnknownTopicOrPartition)
	assert.False(t, consumererror.IsPermanent(err), "expected retriable error")
	failed, ok := errors.AsType[*kafkaclient.FailedRecordsError](err)
	require.True(t, ok)
	assert.Equal(t, 1, failed.Dropped)

	kr, ok := req.(*kafkarequest.Request)
	require.True(t, ok)
	retry, ok := kr.OnError(err).(*kafkarequest.Request)
	require.True(t, ok)
	require.Len(t, retry.Records(), 2)
	for i, body := range []string{"missing-1", "missing-2"} {
		assert.Equal(t, "non_existing_topic", retry.Records()[i].Topic)
		assert.Contains(t, string(retry.Records()[i].Value), body)
	}
}

func TestRequestConverter_NotStarted(t *testing.T) {
	exp := newTracesExporter(*createDefaultConfig().(*Config), exportertest.NewNopSettings(metadata.Type))
	_, err := newRequestConverter(exp)(t.Context(), testdata.GenerateTraces(1))
	assert.Error(t, err)
}

func TestRequestPusher_NotStarted(t *testing.T) {
	exp := newTracesExporter(*createDefaultConfig().(*Config), exportertest.NewNopSettings(metadata.Type))
	err := newRequestPusher(exp)(t.Context(), fakeRequest{})
	assert.Error(t, err)
}

func TestRequestPusher_WrongRequestType(t *testing.T) {
	config := createDefaultConfig().(*Config)
	exp, _ := newKgoMockTracesExporter(t, *config, componenttest.NewNopHost(), config.Traces.Topic)
	err := newRequestPusher(exp)(t.Context(), fakeRequest{})
	assert.Error(t, err)
}

// fakeRequest is an arbitrary xexporterhelper.Request implementation used to
// exercise the type-assertion failure path in the request pusher.
type fakeRequest struct{}

func (fakeRequest) ItemsCount() int { return 0 }
func (fakeRequest) BytesSize() int  { return 0 }
func (fakeRequest) MergeSplit(context.Context, int, exporterhelper.RequestSizerType, xexporterhelper.Request) ([]xexporterhelper.Request, error) {
	return nil, nil
}

func TestCreateExporters_RequestTypeGateEnabled(t *testing.T) {
	setUseRequestTypeFeatureGate(t, true)

	conf := applyConfigOption(func(conf *Config) {
		conf.ClientConfig.Metadata.Full = false
		conf.ClientConfig.Brokers = []string{"invalid:9092"}
	})
	f := NewFactory()

	t.Run("traces", func(t *testing.T) {
		exp, err := f.CreateTraces(t.Context(), exportertest.NewNopSettings(metadata.Type), conf)
		require.NoError(t, err)
		require.NoError(t, exp.Start(t.Context(), componenttest.NewNopHost()))
		require.NoError(t, exp.Shutdown(t.Context()))
	})
	t.Run("metrics", func(t *testing.T) {
		exp, err := f.CreateMetrics(t.Context(), exportertest.NewNopSettings(metadata.Type), conf)
		require.NoError(t, err)
		require.NoError(t, exp.Start(t.Context(), componenttest.NewNopHost()))
		require.NoError(t, exp.Shutdown(t.Context()))
	})
	t.Run("logs", func(t *testing.T) {
		exp, err := f.CreateLogs(t.Context(), exportertest.NewNopSettings(metadata.Type), conf)
		require.NoError(t, err)
		require.NoError(t, exp.Start(t.Context(), componenttest.NewNopHost()))
		require.NoError(t, exp.Shutdown(t.Context()))
	})
	t.Run("profiles", func(t *testing.T) {
		exp, err := f.(xexporter.Factory).CreateProfiles(t.Context(), exportertest.NewNopSettings(metadata.Type), conf)
		require.NoError(t, err)
		require.NoError(t, exp.Start(t.Context(), componenttest.NewNopHost()))
		require.NoError(t, exp.Shutdown(t.Context()))
	})
}

func TestRecordRetriesOpts(t *testing.T) {
	defaultClient, err := kgo.NewClient()
	require.NoError(t, err)
	t.Cleanup(defaultClient.Close)
	defaultRetries := defaultClient.OptValue(kgo.RecordRetries)

	for name, tc := range map[string]struct {
		gate    bool
		retries any
	}{
		"gate_disabled": {gate: false, retries: defaultRetries},
		"gate_enabled":  {gate: true, retries: int64(recordRetries)},
	} {
		t.Run(name, func(t *testing.T) {
			setUseRequestTypeFeatureGate(t, tc.gate)
			client, err := kgo.NewClient(recordRetriesOpts()...)
			require.NoError(t, err)
			t.Cleanup(client.Close)
			assert.Equal(t, tc.retries, client.OptValue(kgo.RecordRetries))
		})
	}
}

// TestRetryOnFailureAfterRecordRetries ensures we fallback to `retry_on_failure` after client retries are exhausted
func TestRetryOnFailureAfterRecordRetries(t *testing.T) {
	const failedProduces = recordRetries + 1

	for name, tc := range map[string]struct {
		gate bool
		// Number of times ExportData returns an error to exporterhelper.
		wantExportFailures int
	}{
		// franz-go gives up after recordRetries, and retry_on_failure resends.
		"gate_enabled": {gate: true, wantExportFailures: 1},
		// franz-go retries without limit, so retry_on_failure is not needed.
		"gate_disabled": {gate: false, wantExportFailures: 0},
	} {
		t.Run(name, func(t *testing.T) {
			setUseRequestTypeFeatureGate(t, tc.gate)

			cluster, clientCfg := kafkatest.NewCluster(t, kfake.SeedTopics(1, "otlp_logs"))
			var produces atomic.Int32
			cluster.ControlKey(int16(kmsg.Produce), func(req kmsg.Request) (kmsg.Response, error, bool) {
				cluster.KeepControl()
				if produces.Add(1) > failedProduces {
					return nil, nil, false
				}

				return produceErrorResponse(req.(*kmsg.ProduceRequest), kerr.RequestTimedOut), nil, true
			})

			cfg := createDefaultConfig().(*Config)
			cfg.ClientConfig = clientCfg
			cfg.ClientConfig.Metadata.Retry.Backoff = 10 * time.Millisecond
			cfg.QueueBatchConfig = configoptional.None[exporterhelper.QueueBatchConfig]()
			cfg.BackOffConfig.InitialInterval = 10 * time.Millisecond

			core, observed := observer.New(zap.ErrorLevel)
			set := exportertest.NewNopSettings(metadata.Type)
			set.Logger = zap.New(core)

			exp, err := NewFactory().CreateLogs(t.Context(), set, cfg)
			require.NoError(t, err)
			require.NoError(t, exp.Start(t.Context(), componenttest.NewNopHost()))
			defer func() { require.NoError(t, exp.Shutdown(t.Context())) }()

			require.NoError(t, exp.ConsumeLogs(t.Context(), testdata.GenerateLogs(1)))

			assert.Equal(t, int32(failedProduces+1), produces.Load())
			assert.Len(t, observed.FilterMessage("kafka records export failed").All(), tc.wantExportFailures)
			records := fetchKgoRecords(t, cluster.ListenAddrs(), cfg.Logs.Topic, 1)
			assert.Len(t, records, 1)
		})
	}
}

func produceErrorResponse(req *kmsg.ProduceRequest, err *kerr.Error) *kmsg.ProduceResponse {
	resp := req.ResponseKind().(*kmsg.ProduceResponse)
	for _, reqTopic := range req.Topics {
		topic := kmsg.NewProduceResponseTopic()
		topic.Topic = reqTopic.Topic
		topic.TopicID = reqTopic.TopicID
		for _, reqPartition := range reqTopic.Partitions {
			partition := kmsg.NewProduceResponseTopicPartition()
			partition.Partition = reqPartition.Partition
			partition.ErrorCode = err.Code
			topic.Partitions = append(topic.Partitions, partition)
		}
		resp.Topics = append(resp.Topics, topic)
	}
	return resp
}
