// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package remotetapprocessor

import (
	"net"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/config/confighttp"
	"go.opentelemetry.io/collector/config/confignet"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/processor/processortest"
	"golang.org/x/net/websocket"
	"golang.org/x/time/rate"

	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/remotetapprocessor/internal/metadata"
)

// TestClientDisconnectDoesNotBlockConsume guards against a deadlock where a
// failed websocket write left ConsumeLogs blocked forever.
func TestClientDisconnectDoesNotBlockConsume(t *testing.T) {
	serverConfig := confighttp.NewDefaultServerConfig()
	serverConfig.NetAddr = confignet.AddrConfig{
		Transport: "tcp",
		Endpoint:  "localhost:12001",
	}
	cfg := &Config{
		ServerConfig: serverConfig,
		Limit:        rate.Inf,
	}
	processor, err := NewFactory().CreateLogs(t.Context(), processortest.NewNopSettings(metadata.Type), cfg,
		&consumertest.LogsSink{})
	require.NoError(t, err)
	require.NoError(t, processor.Start(t.Context(), componenttest.NewNopHost()))
	rawConn, err := net.Dial("tcp", "localhost:12001")
	require.NoError(t, err)
	wsConfig, err := websocket.NewConfig("http://localhost:12001", "http://localhost:12001")
	require.NoError(t, err)
	wsConn := newTestClient(t, wsConfig, rawConn)
	requireClientWaitingForData(t, cfg)
	require.NoError(t, wsConn.Close())

	log := plog.NewLogs()
	log.ResourceLogs().AppendEmpty().ScopeLogs().AppendEmpty().LogRecords().AppendEmpty().Body().SetStr("foo")
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 1000 {
			_ = processor.ConsumeLogs(t.Context(), log)
		}
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		// Shutdown is skipped here because it would block on the same lock.
		t.Fatal("ConsumeLogs blocked after the websocket client disconnected")
	}
	require.NoError(t, processor.Shutdown(t.Context()))
}
