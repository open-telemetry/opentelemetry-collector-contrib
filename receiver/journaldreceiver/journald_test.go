// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build linux

package journaldreceiver

import (
	"bytes"
	"maps"
	"os"
	"path/filepath"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/confmap/confmaptest"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/receiver/receivertest"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/coreinternal/consumerretry"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/adapter"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/operator"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/operator/input/journald"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/journaldreceiver/internal/metadata"
)

func TestLoadConfig(t *testing.T) {
	cm, err := confmaptest.LoadConf(filepath.Join("testdata", "config.yaml"))
	require.NoError(t, err)
	factory := newFactoryAdapter()
	cfg := factory.CreateDefaultConfig()

	sub, err := cm.Sub(component.NewIDWithName(metadata.Type, "").String())
	require.NoError(t, err)
	require.NoError(t, sub.Unmarshal(cfg))

	assert.Equal(t, testdataConfigYaml(), cfg)
}

func TestInputConfigFailure(t *testing.T) {
	sink := new(consumertest.LogsSink)
	factory := newFactoryAdapter()
	badCfg := &JournaldConfig{
		BaseConfig: adapter.BaseConfig{
			Operators: []operator.Config{},
		},
		InputConfig: func() journald.Config {
			c := journald.NewConfig()
			c.StartAt = "middle"
			return *c
		}(),
	}
	receiver, err := factory.CreateLogs(t.Context(), receivertest.NewNopSettings(metadata.Type), badCfg, sink)
	require.Error(t, err, "receiver creation should fail if input config isn't valid")
	require.Nil(t, receiver, "receiver creation should fail if input config isn't valid")
}

func testdataConfigYaml() *JournaldConfig {
	return &JournaldConfig{
		BaseConfig: adapter.BaseConfig{
			Operators:      []operator.Config{},
			RetryOnFailure: consumerretry.NewDefaultConfig(),
		},
		InputConfig: func() journald.Config {
			c := journald.NewConfig()
			c.Units = []string{"ssh"}
			c.Priority = "info"
			dir := "/run/log/journal"
			c.Directory = &dir
			return *c
		}(),
	}
}

func TestConvertMessageBytes_OTLPMarshaling(t *testing.T) {
	scriptPath := filepath.Join(t.TempDir(), "fake_journalctl.sh")
	script := `#!/bin/sh
cat <<'JSON'
{"__REALTIME_TIMESTAMP":"1700000000000001","__CURSOR":"c1","PRIORITY":"6","CASE":"ff_msg","MESSAGE":[104,105,32,255,32,115,101,99,114,101,116]}
{"__REALTIME_TIMESTAMP":"1700000000000002","__CURSOR":"c2","PRIORITY":"6","CASE":"ansi_msg","MESSAGE":[104,105,32,27,91,51,49,109,114,101,100]}
{"__REALTIME_TIMESTAMP":"1700000000000003","__CURSOR":"c3","PRIORITY":"6","CASE":"rep_str","MESSAGE":["first","second"]}
{"__REALTIME_TIMESTAMP":"1700000000000004","__CURSOR":"c4","PRIORITY":"6","CASE":"rep_mixed","MESSAGE":["plain",[65,255]]}
JSON
exec sleep 5
`
	//nolint:gosec // G306: test script must be executable
	require.NoError(t, os.WriteFile(scriptPath, []byte(script), 0o700))

	sink := new(consumertest.LogsSink)
	factory := newFactoryAdapter()
	cfg := &JournaldConfig{
		BaseConfig: adapter.BaseConfig{
			Operators: []operator.Config{},
		},
		InputConfig: func() journald.Config {
			c := journald.NewConfig()
			c.JournalctlPath = scriptPath
			c.ConvertMessageBytes = true
			return *c
		}(),
	}

	rcv, err := factory.CreateLogs(t.Context(), receivertest.NewNopSettings(metadata.Type), cfg, sink)
	require.NoError(t, err)
	require.NoError(t, rcv.Start(t.Context(), componenttest.NewNopHost()))
	t.Cleanup(func() {
		require.NoError(t, rcv.Shutdown(t.Context()))
	})

	require.Eventually(t, func() bool {
		return sink.LogRecordCount() == 4
	}, 5*time.Second, 50*time.Millisecond)

	jsonMarshaler := &plog.JSONMarshaler{}
	jsonUnmarshaler := &plog.JSONUnmarshaler{}
	protoMarshaler := &plog.ProtoMarshaler{}
	protoUnmarshaler := &plog.ProtoUnmarshaler{}

	extractMessages := func(logs plog.Logs) map[string]any {
		out := make(map[string]any)
		for i := 0; i < logs.ResourceLogs().Len(); i++ {
			rl := logs.ResourceLogs().At(i)
			for j := 0; j < rl.ScopeLogs().Len(); j++ {
				sl := rl.ScopeLogs().At(j)
				for k := 0; k < sl.LogRecords().Len(); k++ {
					lr := sl.LogRecords().At(k)
					body := lr.Body().Map()
					caseVal, ok := body.Get("CASE")
					require.True(t, ok)
					msgVal, ok := body.Get("MESSAGE")
					require.True(t, ok)
					out[caseVal.Str()] = msgVal.AsRaw()
				}
			}
		}
		return out
	}

	jsonMessages := make(map[string]any)
	protoMessages := make(map[string]any)
	for _, batch := range sink.AllLogs() {
		jsonBytes, err := jsonMarshaler.MarshalLogs(batch)
		require.NoError(t, err)
		assert.True(t, utf8.Valid(jsonBytes), "OTLP JSON must be valid UTF-8")
		assert.False(t, bytes.Contains(jsonBytes, []byte{0xff}), "OTLP JSON must not contain raw 0xff")

		jsonDecoded, err := jsonUnmarshaler.UnmarshalLogs(jsonBytes)
		require.NoError(t, err)
		maps.Copy(jsonMessages, extractMessages(jsonDecoded))

		protoBytes, err := protoMarshaler.MarshalLogs(batch)
		require.NoError(t, err)

		protoDecoded, err := protoUnmarshaler.UnmarshalLogs(protoBytes)
		require.NoError(t, err)
		maps.Copy(protoMessages, extractMessages(protoDecoded))
	}

	expected := map[string]any{
		"ff_msg":    "hi \ufffd secret",
		"ansi_msg":  "hi \x1b[31mred",
		"rep_str":   []any{"first", "second"},
		"rep_mixed": []any{"plain", []any{float64(65), float64(255)}},
	}
	assert.Equal(t, expected, jsonMessages)
	assert.Equal(t, expected, protoMessages)
}
