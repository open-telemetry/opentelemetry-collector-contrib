// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package tencentcloudlogserviceexporter

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	clssdk "github.com/tencentcloud/tencentcloud-cls-sdk-go"
	"go.opentelemetry.io/collector/exporter/exportertest"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"

	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/tencentcloudlogserviceexporter/internal/metadata"
)

func createSimpleLogData(numberOfLogs int) plog.Logs {
	logs := plog.NewLogs()
	logs.ResourceLogs().AppendEmpty() // Add an empty ResourceLogs
	rl := logs.ResourceLogs().AppendEmpty()
	rl.ScopeLogs().AppendEmpty() // Add an empty ScopeLogs
	sl := rl.ScopeLogs().AppendEmpty()

	for i := range numberOfLogs {
		ts := pcommon.Timestamp(int64(i) * time.Millisecond.Nanoseconds())
		logRecord := sl.LogRecords().AppendEmpty()
		logRecord.Body().SetStr("mylog")
		logRecord.Attributes().PutStr("service.name", "myapp")
		logRecord.Attributes().PutStr("my-label", "myapp-type")
		logRecord.Attributes().PutStr("host.name", "myhost")
		logRecord.Attributes().PutStr("custom", "custom")
		logRecord.SetTimestamp(ts)
	}
	sl.LogRecords().AppendEmpty()

	return logs
}

func TestNewLogsExporter(t *testing.T) {
	got, err := newLogsExporter(exportertest.NewNopSettings(metadata.Type), &Config{
		Region:    "ap-beijing",
		LogSet:    "demo-logset",
		Topic:     "demo-topic",
		SecretID:  "demo-secret-id",
		SecretKey: "demo-secret-key-at-least-14-bytes",
	})
	assert.NoError(t, err)
	require.NotNil(t, got)

	// Avoid buffering logs with dummy credentials: the SDK keeps retrying them
	// until Close times out. The send path is covered by TestPushLogsData.
	assert.NoError(t, got.Shutdown(t.Context()))
}

type fakeLogServiceClient struct {
	sentLogs []*clssdk.Log
	sendErr  error
}

func (c *fakeLogServiceClient) sendLogs(logs []*clssdk.Log) error {
	c.sentLogs = append(c.sentLogs, logs...)
	return c.sendErr
}

func (*fakeLogServiceClient) shutdown(context.Context) error {
	return nil
}

func TestPushLogsData(t *testing.T) {
	client := &fakeLogServiceClient{}
	sender := &logServiceLogsSender{client: client}

	require.NoError(t, sender.pushLogsData(t.Context(), createSimpleLogData(3)))
	assert.Len(t, client.sentLogs, 3)

	// A record without a body is dropped by convertLogs and never reaches the SDK.
	require.NoError(t, sender.pushLogsData(t.Context(), createSimpleLogData(0)))
	assert.Len(t, client.sentLogs, 3)

	sendErr := errors.New("send failed")
	client.sendErr = sendErr
	assert.ErrorIs(t, sender.pushLogsData(t.Context(), createSimpleLogData(1)), sendErr)
}

func TestNewLogsExporterFailsWithEmptyConfig(t *testing.T) {
	// The CLS SDK rejects a producer without credentials, so an empty config is an error
	// rather than a silently unusable exporter.
	got, err := newLogsExporter(exportertest.NewNopSettings(metadata.Type), &Config{})
	assert.Error(t, err)
	require.Nil(t, got)
}
