// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package snmpreceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/snmpreceiver"

import (
	"context"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gosnmp/gosnmp"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/receiver/receivertest"

	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/snmpreceiver/internal/metadata"
)

func TestTrapReceiverNotificationVarbindLimit(t *testing.T) {
	for _, tc := range []struct {
		name    string
		limit   int
		allowed bool
	}{
		{name: "above limit", limit: 2},
		{name: "at limit", limit: 3, allowed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tt := componenttest.NewTelemetry()
			t.Cleanup(func() { require.NoError(t, tt.Shutdown(context.WithoutCancel(t.Context()))) })
			settings := receivertest.NewNopSettings(metadata.Type)
			settings.TelemetrySettings = tt.NewTelemetrySettings()
			sink := &consumertest.LogsSink{}
			cfg := defaultTrapsConfig()
			cfg.ListenAddress = "127.0.0.1:0"
			cfg.MaxVarbindsPerNotification = tc.limit
			r := newLifecycleTrapReceiver(t, cfg, settings, sink)
			require.NoError(t, r.Start(t.Context(), componenttest.NewNopHost()))
			sender, err := net.DialUDP("udp", nil, r.conn.LocalAddr().(*net.UDPAddr))
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, sender.Close()) })
			_, err = sender.Write(lifecycleTrapWire(t, gosnmp.InformRequest))
			require.NoError(t, err)
			require.Eventually(t, func() bool { return len(tt.SpanRecorder.Ended()) == 1 }, 3*time.Second, time.Millisecond)
			require.Eventually(t, func() bool { return r.pendingBytes.Load() == 0 }, 3*time.Second, time.Millisecond)

			readTrapQueueAcknowledgment(t, sender, tc.allowed)
			if tc.allowed {
				require.Equal(t, 1, sink.LogRecordCount())
				require.Equal(t, int64(1), lifecycleTrapMetric(t, tt, "otelcol_receiver_accepted_log_records"))
			} else {
				require.Zero(t, sink.LogRecordCount())
				require.Equal(t, int64(1), lifecycleTrapMetric(t, tt, "otelcol_receiver_refused_log_records"))
			}
		})
	}
}

func TestTrapReceiverByteBudgetIncludesQueuedAndActiveNotifications(t *testing.T) {
	tt := componenttest.NewTelemetry()
	t.Cleanup(func() { require.NoError(t, tt.Shutdown(context.WithoutCancel(t.Context()))) })
	settings := receivertest.NewNopSettings(metadata.Type)
	settings.TelemetrySettings = tt.NewTelemetrySettings()
	sender, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, sender.Close()) })
	wire := lifecycleTrapWire(t, gosnmp.InformRequest)
	decoder := gosnmp.GoSNMP{}
	packet, err := decoder.SnmpDecodePacket(wire)
	require.NoError(t, err)
	logs, err := decodeTrap(packet, sender.LocalAddr().(*net.UDPAddr), time.Now(), false)
	require.NoError(t, err)
	logs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Attributes().PutStr("site", "lab")
	size := int64((&plog.ProtoMarshaler{}).LogsSize(logs))
	require.Positive(t, size)

	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	releaseConsumer := sync.OnceFunc(func() { close(release) })
	var delivered atomic.Int32
	next, err := consumer.NewLogs(func(ctx context.Context, data plog.Logs) error {
		// Ownership transfers downstream; reservation cleanup must not inspect
		// the logs after this call has moved their contents.
		data.MoveTo(plog.NewLogs())
		if delivered.Add(1) == 1 {
			entered <- struct{}{}
		}
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}, consumer.WithCapabilities(consumer.Capabilities{MutatesData: true}))
	require.NoError(t, err)
	cfg := defaultTrapsConfig()
	cfg.ListenAddress = "127.0.0.1:0"
	cfg.QueueSize = 2
	cfg.QueueSizeBytes = 2 * size
	cfg.Attributes = map[string]string{"site": "lab"}
	r := newLifecycleTrapReceiver(t, cfg, settings, next)
	t.Cleanup(releaseConsumer)
	require.NoError(t, r.Start(t.Context(), componenttest.NewNopHost()))
	send := func() {
		_, writeErr := sender.WriteToUDP(wire, r.conn.LocalAddr().(*net.UDPAddr))
		require.NoError(t, writeErr)
	}

	send()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("consumer did not receive the admitted notification")
	}
	readTrapQueueAcknowledgment(t, sender, true)
	require.Equal(t, size, r.pendingBytes.Load(), "an active delivery must keep its byte reservation")

	send()
	readTrapQueueAcknowledgment(t, sender, true)
	require.Len(t, r.queue, 1)
	require.Equal(t, 2*size, r.pendingBytes.Load(), "queued and active notifications share the byte budget")

	send()
	require.Eventually(t, func() bool { return len(tt.SpanRecorder.Ended()) == 1 }, 3*time.Second, time.Millisecond)
	readTrapQueueAcknowledgment(t, sender, false)
	require.Len(t, r.queue, 1, "the byte budget must reject while a queue slot is still available")
	require.Equal(t, int32(1), delivered.Load())
	require.Equal(t, 2*size, r.pendingBytes.Load(), "rejection must preserve the admitted reservations")
	require.Equal(t, int64(1), lifecycleTrapMetric(t, tt, "otelcol_receiver_refused_log_records"))

	releaseConsumer()
	require.Eventually(t, func() bool { return r.pendingBytes.Load() == 0 }, 3*time.Second, time.Millisecond)
	send()
	readTrapQueueAcknowledgment(t, sender, true)
	shutdownLifecycleTrap(t, r)
	require.Equal(t, int32(3), delivered.Load(), "released capacity must admit the next notification")
	require.Zero(t, r.pendingBytes.Load())
	require.Equal(t, int64(3), lifecycleTrapMetric(t, tt, "otelcol_receiver_accepted_log_records"))
}

func readTrapQueueAcknowledgment(t *testing.T, sender *net.UDPConn, allowed bool) {
	t.Helper()
	wait := 3 * time.Second
	if !allowed {
		wait = 50 * time.Millisecond
	}
	require.NoError(t, sender.SetReadDeadline(time.Now().Add(wait)))
	_, _, err := sender.ReadFromUDP(make([]byte, 1024))
	if allowed {
		require.NoError(t, err, "an admitted inform must be acknowledged")
		return
	}
	var timeout net.Error
	require.ErrorAs(t, err, &timeout)
	require.True(t, timeout.Timeout(), "a refused inform must not be acknowledged")
}
