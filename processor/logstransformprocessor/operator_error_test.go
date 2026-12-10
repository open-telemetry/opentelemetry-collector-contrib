// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package logstransformprocessor

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/processor/processortest"

	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/logstransformprocessor/internal/metadata"
)

// TestProcessorKeepsBatchAfterOperatorError guards against dropping the rest
// of a batch when an operator returns an error for one entry.
func TestProcessorKeepsBatchAfterOperatorError(t *testing.T) {
	tln := new(consumertest.LogsSink)
	ltp, err := NewFactory().CreateLogs(t.Context(), processortest.NewNopSettings(metadata.Type), cfg, tln)
	require.NoError(t, err)
	require.NoError(t, ltp.Start(t.Context(), componenttest.NewNopHost()))
	defer func() {
		require.NoError(t, ltp.Shutdown(t.Context()))
	}()

	ld := plog.NewLogs()
	records := ld.ResourceLogs().AppendEmpty().ScopeLogs().AppendEmpty().LogRecords()
	// The first record does not match the regex, so the parser sends it on
	// unchanged (default on_error: send) and returns an error.
	records.AppendEmpty().Body().SetStr("does not match")
	records.AppendEmpty().Body().SetStr("2024-01-01 01:23:45 INFO second")
	records.AppendEmpty().Body().SetStr("2024-01-01 01:23:46 INFO third")
	require.NoError(t, ltp.ConsumeLogs(t.Context(), ld))

	assert.Eventually(t, func() bool {
		return tln.LogRecordCount() == 3
	}, 2*time.Second, 10*time.Millisecond, "got %d log records", tln.LogRecordCount())
	t.Logf("log records: %d", tln.LogRecordCount())
}
