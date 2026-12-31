// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package otlpjsonfilereceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/otlpjsonfilereceiver"

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/confmap/confmaptest"
	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/consumer/xconsumer"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/pprofile"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/collector/pdata/testdata"
	"go.opentelemetry.io/collector/receiver/receivertest"
	"go.opentelemetry.io/collector/receiver/xreceiver"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/fileconsumer"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/fileconsumer/attrs"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/fileconsumer/matcher"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/otlpjsonfilereceiver/internal/metadata"
)

func TestDefaultConfig(t *testing.T) {
	factory := NewFactory()
	cfg := factory.CreateDefaultConfig()
	require.NotNil(t, cfg, "failed to create default config")
	require.NoError(t, componenttest.CheckConfigStruct(cfg))
}

func TestInvalidProfilesJSONDoesNotStopFollowingRecord(t *testing.T) {
	dir := t.TempDir()

	cfg := createDefaultConfig().(*Config)
	cfg.Config.Include = []string{filepath.Join(dir, "*")}
	cfg.Config.StartAt = "beginning"
	cfg.Config.PollInterval = 10 * time.Millisecond

	valid, err := (&pprofile.JSONMarshaler{}).MarshalProfiles(testdata.GenerateProfiles(1))
	require.NoError(t, err)

	content := append([]byte("{invalid\n"), valid...)
	content = append(content, '\n')

	require.NoError(t, os.WriteFile(
		filepath.Join(dir, "profiles.json"),
		content,
		0o600,
	))

	sink := new(consumertest.ProfilesSink)

	receiver, err := NewFactory().(xreceiver.Factory).CreateProfiles(
		t.Context(),
		receivertest.NewNopSettings(metadata.Type),
		cfg,
		sink,
	)
	require.NoError(t, err)

	require.NoError(t, receiver.Start(t.Context(), componenttest.NewNopHost()))
	t.Cleanup(func() {
		require.NoError(t, receiver.Shutdown(t.Context()))
	})

	require.Eventually(t,
		func() bool {
			return sink.ProfileCount() == 1
		},
		3*time.Second,
		10*time.Millisecond,
	)
}

func TestFileProfilesReceiver(t *testing.T) {
	tempFolder := t.TempDir()
	factory := NewFactory()
	cfg := createDefaultConfig().(*Config)
	cfg.Config.Include = []string{filepath.Join(tempFolder, "*")}
	cfg.Config.StartAt = "beginning"
	sink := new(consumertest.ProfilesSink)
	receiver, err := factory.(xreceiver.Factory).CreateProfiles(t.Context(), receivertest.NewNopSettings(metadata.Type), cfg, sink)
	assert.NoError(t, err)
	err = receiver.Start(t.Context(), componenttest.NewNopHost())
	require.NoError(t, err)

	pd := testdata.GenerateProfiles(1)
	marshaler := &pprofile.JSONMarshaler{}
	b, err := marshaler.MarshalProfiles(pd)
	assert.NoError(t, err)
	b = append(b, '\n')
	err = os.WriteFile(filepath.Join(tempFolder, "profiles.json"), b, 0o600)
	assert.NoError(t, err)
	time.Sleep(1 * time.Second)

	// MarshalProfiles applies changes to pd, by replacing strings with references.
	// Therefore, use unmarshal to get expected profiles with resolved string references
	unmarshaler := &pprofile.JSONUnmarshaler{}
	expected, err := unmarshaler.UnmarshalProfiles(b[:len(b)-1]) // remove trailing newline
	assert.NoError(t, err)

	// include_file_name is true by default. Profile attributes live in the shared
	// dictionary, so intern the key and the key/value pair and have the profile
	// reference the result by index.
	expectedDic := expected.Dictionary()
	expectedKvu := pprofile.NewKeyValueAndUnit()
	expectedKeyIdx, err := pprofile.SetString(expectedDic.StringTable(), "log.file.name")
	require.NoError(t, err)
	expectedKvu.SetKeyStrindex(expectedKeyIdx)
	expectedKvu.Value().SetStr("profiles.json")
	expectedAttrIdx, err := pprofile.SetAttribute(expectedDic.AttributeTable(), expectedKvu)
	require.NoError(t, err)
	expected.ResourceProfiles().At(0).ScopeProfiles().At(0).Profiles().At(0).
		AttributeIndices().Append(expectedAttrIdx)

	require.Len(t, sink.AllProfiles(), 1)
	got := sink.AllProfiles()[0]
	assert.Equal(t, expected, got)

	// Resolve the indices back into a map as well, so the assertion above cannot
	// pass just because expected and got were built with the same helpers.
	gotDic := got.Dictionary()
	gotAttrs, err := pprofile.FromAttributeIndices(gotDic.AttributeTable(),
		got.ResourceProfiles().At(0).ScopeProfiles().At(0).Profiles().At(0), gotDic)
	require.NoError(t, err)
	gotFileName, ok := gotAttrs.Get("log.file.name")
	require.True(t, ok, "log.file.name is missing from the profile attributes")
	assert.Equal(t, "profiles.json", gotFileName.Str())

	err = receiver.Shutdown(t.Context())
	assert.NoError(t, err)
}

func TestAppendToProfile(t *testing.T) {
	newProfile := func() (pprofile.ProfilesDictionary, pprofile.Profile) {
		profiles := pprofile.NewProfiles()
		profile := profiles.ResourceProfiles().AppendEmpty().
			ScopeProfiles().AppendEmpty().Profiles().AppendEmpty()
		return profiles.Dictionary(), profile
	}

	t.Run("supported types", func(t *testing.T) {
		dic, profile := newProfile()
		require.NoError(t, appendToProfile(map[string]any{
			"str": "a", "int": 1, "float": 2.5, "bool": true,
			"unsupported": []string{"dropped"},
		}, dic, profile))

		attrs, err := pprofile.FromAttributeIndices(dic.AttributeTable(), profile, dic)
		require.NoError(t, err)
		assert.Equal(t, map[string]any{
			"str": "a", "int": int64(1), "float": 2.5, "bool": true,
		}, attrs.AsRaw())
	})

	t.Run("existing key is replaced, not duplicated", func(t *testing.T) {
		dic, profile := newProfile()
		require.NoError(t, appendToProfile(map[string]any{"log.file.name": "old.json"}, dic, profile))
		require.NoError(t, appendToProfile(map[string]any{"log.file.name": "new.json"}, dic, profile))

		assert.Equal(t, 1, profile.AttributeIndices().Len())
		attrs, err := pprofile.FromAttributeIndices(dic.AttributeTable(), profile, dic)
		require.NoError(t, err)
		assert.Equal(t, map[string]any{"log.file.name": "new.json"}, attrs.AsRaw())
	})

	t.Run("unrelated attributes are preserved", func(t *testing.T) {
		dic, profile := newProfile()
		require.NoError(t, appendToProfile(map[string]any{"keep": "me"}, dic, profile))
		require.NoError(t, appendToProfile(map[string]any{"log.file.name": "profiles.json"}, dic, profile))

		attrs, err := pprofile.FromAttributeIndices(dic.AttributeTable(), profile, dic)
		require.NoError(t, err)
		assert.Equal(t, map[string]any{
			"keep": "me", "log.file.name": "profiles.json",
		}, attrs.AsRaw())
	})
}

func TestFileTracesReceiver(t *testing.T) {
	tempFolder := t.TempDir()
	factory := NewFactory()
	cfg := createDefaultConfig().(*Config)
	cfg.Config.Include = []string{filepath.Join(tempFolder, "*")}
	cfg.Config.StartAt = "beginning"
	sink := new(consumertest.TracesSink)
	receiver, err := factory.CreateTraces(t.Context(), receivertest.NewNopSettings(metadata.Type), cfg, sink)
	assert.NoError(t, err)
	err = receiver.Start(t.Context(), componenttest.NewNopHost())
	require.NoError(t, err)

	td := testdata.GenerateTraces(1)
	marshaler := &ptrace.JSONMarshaler{}
	b, err := marshaler.MarshalTraces(td)
	assert.NoError(t, err)
	b = append(b, '\n')
	err = os.WriteFile(filepath.Join(tempFolder, "traces.json"), b, 0o600)
	assert.NoError(t, err)
	time.Sleep(1 * time.Second)

	// include_file_name is true by default
	td.ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0).Attributes().PutStr("log.file.name", "traces.json")

	require.Len(t, sink.AllTraces(), 1)
	assert.Equal(t, td, sink.AllTraces()[0])
	err = receiver.Shutdown(t.Context())
	assert.NoError(t, err)
}

func TestFileMetricsReceiver(t *testing.T) {
	tempFolder := t.TempDir()
	factory := NewFactory()
	cfg := createDefaultConfig().(*Config)
	cfg.Config.Include = []string{filepath.Join(tempFolder, "*")}
	cfg.Config.StartAt = "beginning"
	sink := new(consumertest.MetricsSink)
	receiver, err := factory.CreateMetrics(t.Context(), receivertest.NewNopSettings(metadata.Type), cfg, sink)
	assert.NoError(t, err)
	err = receiver.Start(t.Context(), componenttest.NewNopHost())
	assert.NoError(t, err)

	md := testdata.GenerateMetrics(1)
	marshaler := &pmetric.JSONMarshaler{}
	b, err := marshaler.MarshalMetrics(md)
	assert.NoError(t, err)
	b = append(b, '\n')
	err = os.WriteFile(filepath.Join(tempFolder, "metrics.json"), b, 0o600)
	assert.NoError(t, err)
	time.Sleep(1 * time.Second)

	// include_file_name is true by default
	md.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Metadata().PutStr("log.file.name", "metrics.json")

	require.Len(t, sink.AllMetrics(), 1)
	assert.Equal(t, md, sink.AllMetrics()[0])
	err = receiver.Shutdown(t.Context())
	assert.NoError(t, err)
}

func TestFileMetricsReceiverWithReplay(t *testing.T) {
	tempFolder := t.TempDir()
	factory := NewFactory()
	cfg := createDefaultConfig().(*Config)
	cfg.Config.Include = []string{filepath.Join(tempFolder, "*")}
	cfg.Config.StartAt = "beginning"
	cfg.ReplayFile = true
	cfg.Config.PollInterval = 5 * time.Second
	cfg.Config.IncludeFileName = false

	sink := new(consumertest.MetricsSink)
	receiver, err := factory.CreateMetrics(t.Context(), receivertest.NewNopSettings(metadata.Type), cfg, sink)
	assert.NoError(t, err)
	err = receiver.Start(t.Context(), componenttest.NewNopHost())
	assert.NoError(t, err)

	md := testdata.GenerateMetrics(5)
	marshaler := &pmetric.JSONMarshaler{}
	b, err := marshaler.MarshalMetrics(md)
	assert.NoError(t, err)
	b = append(b, '\n')
	err = os.WriteFile(filepath.Join(tempFolder, "metrics.json"), b, 0o600)
	assert.NoError(t, err)

	// Wait for the first poll to complete.
	time.Sleep(cfg.Config.PollInterval + time.Second)
	require.Len(t, sink.AllMetrics(), 1)
	assert.Equal(t, md, sink.AllMetrics()[0])

	// Reset the sink and assert that the next poll replays all the existing metrics.
	sink.Reset()
	time.Sleep(cfg.Config.PollInterval + time.Second)
	require.Len(t, sink.AllMetrics(), 1)
	assert.Equal(t, md, sink.AllMetrics()[0])

	err = receiver.Shutdown(t.Context())
	assert.NoError(t, err)
}

func TestFileLogsReceiver(t *testing.T) {
	tempFolder := t.TempDir()
	factory := NewFactory()
	cfg := createDefaultConfig().(*Config)
	cfg.Config.Include = []string{filepath.Join(tempFolder, "*")}
	cfg.Config.StartAt = "beginning"
	sink := new(consumertest.LogsSink)
	receiver, err := factory.CreateLogs(t.Context(), receivertest.NewNopSettings(metadata.Type), cfg, sink)
	assert.NoError(t, err)
	err = receiver.Start(t.Context(), componenttest.NewNopHost())
	assert.NoError(t, err)

	ld := testdata.GenerateLogs(1)
	marshaler := &plog.JSONMarshaler{}
	b, err := marshaler.MarshalLogs(ld)
	assert.NoError(t, err)
	b = append(b, '\n')
	err = os.WriteFile(filepath.Join(tempFolder, "logs.json"), b, 0o600)
	assert.NoError(t, err)
	time.Sleep(1 * time.Second)

	// include_file_name is true by default
	ld.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Attributes().PutStr("log.file.name", "logs.json")

	require.Len(t, sink.AllLogs(), 1)
	assert.Equal(t, ld, sink.AllLogs()[0])
	err = receiver.Shutdown(t.Context())
	assert.NoError(t, err)
}

func testdataConfigYamlAsMap() *Config {
	return &Config{
		Config: fileconsumer.Config{
			Resolver: attrs.Resolver{
				IncludeFileName:         true,
				IncludeFilePath:         false,
				IncludeFileNameResolved: false,
				IncludeFilePathResolved: false,
			},
			PollInterval:       200 * time.Millisecond,
			Encoding:           "utf-8",
			StartAt:            "end",
			FingerprintSize:    1000,
			InitialBufferSize:  16 * 1024,
			MaxLogSize:         1024 * 1024,
			MaxLogSizeBehavior: fileconsumer.MaxLogSizeBehaviorSplit,
			MaxConcurrentFiles: 1024,
			FlushPeriod:        500 * time.Millisecond,
			OnTruncate:         "ignore",
			Criteria: matcher.Criteria{
				Include: []string{"/var/log/*.log"},
				Exclude: []string{"/var/log/example.log"},
			},
		},
	}
}

func TestLoadConfig(t *testing.T) {
	cm, err := confmaptest.LoadConf(filepath.Join("testdata", "config.yaml"))
	require.NoError(t, err)
	factory := NewFactory()
	cfg := factory.CreateDefaultConfig()

	sub, err := cm.Sub(component.NewIDWithName(metadata.Type, "").String())
	require.NoError(t, err)
	require.NoError(t, sub.Unmarshal(cfg))

	assert.Equal(t, testdataConfigYamlAsMap(), cfg)
}

func TestFileMixedSignals(t *testing.T) {
	tempFolder := t.TempDir()
	factory := NewFactory()
	cfg := createDefaultConfig().(*Config)
	cfg.Config.Include = []string{filepath.Join(tempFolder, "*")}
	cfg.Config.StartAt = "beginning"
	cfg.Config.IncludeFileName = false
	cs := receivertest.NewNopSettings(metadata.Type)
	ms := new(consumertest.MetricsSink)
	mr, err := factory.CreateMetrics(t.Context(), cs, cfg, ms)
	assert.NoError(t, err)
	err = mr.Start(t.Context(), componenttest.NewNopHost())
	assert.NoError(t, err)
	ts := new(consumertest.TracesSink)
	tr, err := factory.CreateTraces(t.Context(), cs, cfg, ts)
	assert.NoError(t, err)
	err = tr.Start(t.Context(), componenttest.NewNopHost())
	assert.NoError(t, err)
	ls := new(consumertest.LogsSink)
	lr, err := factory.CreateLogs(t.Context(), cs, cfg, ls)
	assert.NoError(t, err)
	err = lr.Start(t.Context(), componenttest.NewNopHost())
	assert.NoError(t, err)
	ps := new(consumertest.ProfilesSink)
	pr, err := factory.(xreceiver.Factory).CreateProfiles(t.Context(), cs, cfg, ps)
	assert.NoError(t, err)
	err = pr.Start(t.Context(), componenttest.NewNopHost())
	assert.NoError(t, err)

	md := testdata.GenerateMetrics(5)
	marshaler := &pmetric.JSONMarshaler{}
	b, err := marshaler.MarshalMetrics(md)
	assert.NoError(t, err)
	td := testdata.GenerateTraces(2)
	tmarshaler := &ptrace.JSONMarshaler{}
	b2, err := tmarshaler.MarshalTraces(td)
	assert.NoError(t, err)
	ld := testdata.GenerateLogs(5)
	lmarshaler := &plog.JSONMarshaler{}
	b3, err := lmarshaler.MarshalLogs(ld)
	assert.NoError(t, err)
	pd := testdata.GenerateProfiles(5)
	pmarshaler := &pprofile.JSONMarshaler{}
	b4, err := pmarshaler.MarshalProfiles(pd)
	assert.NoError(t, err)
	b = append(b, '\n')
	b = append(b, b2...)
	b = append(b, '\n')
	b = append(b, b3...)
	b = append(b, '\n')
	b = append(b, b4...)
	b = append(b, '\n')
	err = os.WriteFile(filepath.Join(tempFolder, "metrics.json"), b, 0o600)
	assert.NoError(t, err)
	time.Sleep(1 * time.Second)

	// Unmarshal to get expected profiles with resolved string references
	punmarshaler := &pprofile.JSONUnmarshaler{}
	expectedProfiles, err := punmarshaler.UnmarshalProfiles(b4)
	assert.NoError(t, err)

	require.Len(t, ms.AllMetrics(), 1)
	assert.Equal(t, md, ms.AllMetrics()[0])
	require.Len(t, ts.AllTraces(), 1)
	assert.Equal(t, td, ts.AllTraces()[0])
	require.Len(t, ls.AllLogs(), 1)
	assert.Equal(t, ld, ls.AllLogs()[0])
	require.Len(t, ps.AllProfiles(), 1)
	assert.Equal(t, expectedProfiles, ps.AllProfiles()[0])
	err = mr.Shutdown(t.Context())
	assert.NoError(t, err)
	err = tr.Shutdown(t.Context())
	assert.NoError(t, err)
	err = lr.Shutdown(t.Context())
	assert.NoError(t, err)
	err = pr.Shutdown(t.Context())
	assert.NoError(t, err)
}

func TestEmptyLine(t *testing.T) {
	t.Run("metrics receiver", func(t *testing.T) {
		tempFolder := t.TempDir()
		cfg := createDefaultConfig().(*Config)
		cfg.Config.Include = []string{filepath.Join(tempFolder, "*")}
		cfg.Config.StartAt = "beginning"
		cs := receivertest.NewNopSettings(metadata.Type)
		ms := new(consumertest.MetricsSink)
		mr, err := NewFactory().CreateMetrics(t.Context(), cs, cfg, ms)
		assert.NoError(t, err)
		err = mr.Start(t.Context(), componenttest.NewNopHost())
		assert.NoError(t, err)
		t.Cleanup(func() {
			assert.NoError(t, mr.Shutdown(t.Context()))
		})
		err = os.WriteFile(filepath.Join(tempFolder, "metrics.json"), []byte{'\n', '\n'}, 0o600)
		assert.NoError(t, err)
		require.EventuallyWithT(t, func(tt *assert.CollectT) {
			require.Empty(tt, ms.AllMetrics())
		}, time.Second, 10*time.Millisecond)
	})

	t.Run("trace receiver", func(t *testing.T) {
		tempFolder := t.TempDir()
		cfg := createDefaultConfig().(*Config)
		cfg.Config.Include = []string{filepath.Join(tempFolder, "*")}
		cfg.Config.StartAt = "beginning"
		cs := receivertest.NewNopSettings(metadata.Type)
		ts := new(consumertest.TracesSink)
		tr, err := NewFactory().CreateTraces(t.Context(), cs, cfg, ts)
		assert.NoError(t, err)
		err = tr.Start(t.Context(), componenttest.NewNopHost())
		assert.NoError(t, err)
		t.Cleanup(func() {
			assert.NoError(t, tr.Shutdown(t.Context()))
		})
		err = os.WriteFile(filepath.Join(tempFolder, "traces.json"), []byte{'\n', '\n'}, 0o600)
		assert.NoError(t, err)
		require.EventuallyWithT(t, func(tt *assert.CollectT) {
			require.Empty(tt, ts.AllTraces())
		}, time.Second, 10*time.Millisecond)
	})

	t.Run("log receiver", func(t *testing.T) {
		tempFolder := t.TempDir()
		cfg := createDefaultConfig().(*Config)
		cfg.Config.Include = []string{filepath.Join(tempFolder, "*")}
		cfg.Config.StartAt = "beginning"
		cs := receivertest.NewNopSettings(metadata.Type)
		ls := new(consumertest.LogsSink)
		lr, err := NewFactory().CreateLogs(t.Context(), cs, cfg, ls)
		assert.NoError(t, err)
		err = lr.Start(t.Context(), componenttest.NewNopHost())
		assert.NoError(t, err)
		t.Cleanup(func() {
			assert.NoError(t, lr.Shutdown(t.Context()))
		})
		err = os.WriteFile(filepath.Join(tempFolder, "logs.json"), []byte{'\n', '\n'}, 0o600)
		assert.NoError(t, err)
		require.EventuallyWithT(t, func(tt *assert.CollectT) {
			require.Empty(tt, ls.AllLogs())
		}, time.Second, 10*time.Millisecond)
	})
}

// movingTracesConsumer takes ownership of the traces it is handed the way
// batchprocessor's background goroutine does: it moves the resource spans out
// of the caller's ptrace.Traces, leaving it empty.
type movingTracesConsumer struct {
	mu   sync.Mutex
	held ptrace.Traces
}

func (*movingTracesConsumer) Capabilities() consumer.Capabilities {
	return consumer.Capabilities{MutatesData: true}
}

func (c *movingTracesConsumer) ConsumeTraces(_ context.Context, td ptrace.Traces) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	td.ResourceSpans().MoveAndAppendTo(c.held.ResourceSpans())
	return nil
}

func (c *movingTracesConsumer) spanCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.held.SpanCount()
}

// movingMetricsConsumer is the metrics counterpart of movingTracesConsumer.
type movingMetricsConsumer struct {
	mu   sync.Mutex
	held pmetric.Metrics
}

func (*movingMetricsConsumer) Capabilities() consumer.Capabilities {
	return consumer.Capabilities{MutatesData: true}
}

func (c *movingMetricsConsumer) ConsumeMetrics(_ context.Context, md pmetric.Metrics) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	md.ResourceMetrics().MoveAndAppendTo(c.held.ResourceMetrics())
	return nil
}

func (c *movingMetricsConsumer) metricCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.held.MetricCount()
}

func assertReceiverCount(t *testing.T, tel *componenttest.Telemetry, metricName string, want int64) {
	t.Helper()
	assert.EventuallyWithT(t, func(tt *assert.CollectT) {
		got, err := tel.GetMetric(metricName)
		if !assert.NoError(tt, err) {
			return
		}
		sum, ok := got.Data.(metricdata.Sum[int64])
		if !assert.True(tt, ok) {
			return
		}
		if assert.Len(tt, sum.DataPoints, 1) {
			assert.Equal(tt, want, sum.DataPoints[0].Value)
		}
	}, 5*time.Second, 10*time.Millisecond)
}

func TestFileTracesReceiverCountsSpansBeforeConsuming(t *testing.T) {
	tempFolder := t.TempDir()
	cfg := createDefaultConfig().(*Config)
	cfg.Config.Include = []string{filepath.Join(tempFolder, "*")}
	cfg.Config.StartAt = "beginning"

	tel := componenttest.NewTelemetry()
	set := receivertest.NewNopSettings(metadata.Type)
	set.TelemetrySettings = tel.NewTelemetrySettings()

	sink := &movingTracesConsumer{held: ptrace.NewTraces()}
	rcvr, err := NewFactory().CreateTraces(t.Context(), set, cfg, sink)
	require.NoError(t, err)
	require.NoError(t, rcvr.Start(t.Context(), componenttest.NewNopHost()))
	t.Cleanup(func() { require.NoError(t, rcvr.Shutdown(t.Context())) })

	td := testdata.GenerateTraces(3)
	want := int64(td.SpanCount())
	require.NotZero(t, want)
	b, err := (&ptrace.JSONMarshaler{}).MarshalTraces(td)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(tempFolder, "traces.json"), append(b, '\n'), 0o600))

	require.EventuallyWithT(t, func(tt *assert.CollectT) {
		assert.Equal(tt, int(want), sink.spanCount())
	}, 5*time.Second, 10*time.Millisecond)
	assertReceiverCount(t, tel, "otelcol_receiver_accepted_spans", want)
}

func TestFileMetricsReceiverCountsMetricsBeforeConsuming(t *testing.T) {
	tempFolder := t.TempDir()
	cfg := createDefaultConfig().(*Config)
	cfg.Config.Include = []string{filepath.Join(tempFolder, "*")}
	cfg.Config.StartAt = "beginning"

	tel := componenttest.NewTelemetry()
	set := receivertest.NewNopSettings(metadata.Type)
	set.TelemetrySettings = tel.NewTelemetrySettings()

	sink := &movingMetricsConsumer{held: pmetric.NewMetrics()}
	rcvr, err := NewFactory().CreateMetrics(t.Context(), set, cfg, sink)
	require.NoError(t, err)
	require.NoError(t, rcvr.Start(t.Context(), componenttest.NewNopHost()))
	t.Cleanup(func() { require.NoError(t, rcvr.Shutdown(t.Context())) })

	md := testdata.GenerateMetrics(3)
	want := int64(md.MetricCount())
	require.NotZero(t, want)
	b, err := (&pmetric.JSONMarshaler{}).MarshalMetrics(md)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(tempFolder, "metrics.json"), append(b, '\n'), 0o600))

	require.EventuallyWithT(t, func(tt *assert.CollectT) {
		assert.Equal(tt, int(want), sink.metricCount())
	}, 5*time.Second, 10*time.Millisecond)
	assertReceiverCount(t, tel, "otelcol_receiver_accepted_metric_points", want)
}

func TestFileProfilesReceiverReportsSamples(t *testing.T) {
	tests := []struct {
		name       string
		consumeErr error
		metric     string
	}{
		{
			name:   "accepted",
			metric: "otelcol_receiver_accepted_profile_samples",
		},
		{
			name:       "refused",
			consumeErr: errors.New("consume failed"),
			metric:     "otelcol_receiver_refused_profile_samples",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tempFolder := t.TempDir()
			cfg := createDefaultConfig().(*Config)
			cfg.Config.Include = []string{filepath.Join(tempFolder, "*")}
			cfg.Config.StartAt = "beginning"

			tel := componenttest.NewTelemetry()
			set := receivertest.NewNopSettings(metadata.Type)
			set.TelemetrySettings = tel.NewTelemetrySettings()

			// Empty the data while consuming, so the samples must be counted before.
			next, err := xconsumer.NewProfiles(func(_ context.Context, pd pprofile.Profiles) error {
				pd.ResourceProfiles().MoveAndAppendTo(pprofile.NewProfiles().ResourceProfiles())
				return tt.consumeErr
			}, consumer.WithCapabilities(consumer.Capabilities{MutatesData: true}))
			require.NoError(t, err)

			rcvr, err := NewFactory().(xreceiver.Factory).CreateProfiles(t.Context(), set, cfg, next)
			require.NoError(t, err)
			require.NoError(t, rcvr.Start(t.Context(), componenttest.NewNopHost()))
			t.Cleanup(func() { require.NoError(t, rcvr.Shutdown(t.Context())) })

			pd := testdata.GenerateProfiles(3)
			want := int64(pd.SampleCount())
			require.NotZero(t, want)
			b, err := (&pprofile.JSONMarshaler{}).MarshalProfiles(pd)
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(filepath.Join(tempFolder, "profiles.json"), append(b, '\n'), 0o600))

			assertReceiverCount(t, tel, tt.metric, want)
		})
	}
}
