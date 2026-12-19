// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package azuremonitorexporter

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/config/configopaque"
	"go.opentelemetry.io/collector/exporter/exportertest"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/ptrace"

	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/azuremonitorexporter/internal/metadata"
)

// An inappropriate config
type badConfig struct{}

func TestCreateTracesRejectsUnexpectedSharedComponent(t *testing.T) {
	settings := exportertest.NewNopSettings(metadata.Type)
	settings.ID = component.NewIDWithName(metadata.Type, "unexpected-shared-component")
	shared := exporters.GetOrAdd(settings.ID, func() component.Component {
		return struct {
			component.StartFunc
			component.ShutdownFunc
		}{}
	})
	t.Cleanup(func() { require.NoError(t, shared.Shutdown(t.Context())) })

	f := &factory{}
	exp, err := f.createTracesExporter(t.Context(), settings, createDefaultConfig())
	require.ErrorContains(t, err, "expected a non-nil Azure Monitor exporter")
	require.Nil(t, exp)
}

func TestCreateTracesUsingSpecificTransportChannel(t *testing.T) {
	// mock transport channel creation
	f := &factory{}
	ctx := t.Context()
	params := exportertest.NewNopSettings(metadata.Type)
	config := createDefaultConfig().(*Config)
	config.ConnectionString = "InstrumentationKey=test-key;IngestionEndpoint=https://test-endpoint/"
	exporter, err := f.createTracesExporter(ctx, params, config)
	assert.NotNil(t, exporter)
	assert.NoError(t, err)
	require.NoError(t, exporter.Shutdown(ctx))
}

func TestCreateTracesUsingDefaultTransportChannel(t *testing.T) {
	// We get the default transport channel creation, if we don't specify one during f creation
	f := factory{}
	ctx := t.Context()
	config := createDefaultConfig().(*Config)
	config.ConnectionString = "InstrumentationKey=test-key;IngestionEndpoint=https://test-endpoint/"
	exporter, err := f.createTracesExporter(ctx, exportertest.NewNopSettings(metadata.Type), config)
	assert.NotNil(t, exporter)
	assert.NoError(t, err)
	require.NoError(t, exporter.Shutdown(ctx))
}

func TestCreateTracesUsingBadConfig(t *testing.T) {
	// We get the default transport channel creation, if we don't specify one during factory creation
	f := factory{}
	ctx := t.Context()
	params := exportertest.NewNopSettings(metadata.Type)

	badConfig := &badConfig{}

	exporter, err := f.createTracesExporter(ctx, params, badConfig)
	assert.Nil(t, exporter)
	assert.Error(t, err)
}

// Tests that one exporter used by a traces and a logs pipeline sends both
// signals' batches on shutdown. The two share a transport channel and the
// service shuts them down one after the other, each flushing its batch.
func TestSharedExporterShutdownSendsEverySignal(t *testing.T) {
	var mu sync.Mutex
	received := map[string]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		zr, err := gzip.NewReader(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		body, err := io.ReadAll(zr)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		lines := bytes.Split(bytes.TrimSpace(body), []byte("\n"))
		mu.Lock()
		for _, line := range lines {
			var envelope struct {
				Data struct {
					BaseType string `json:"baseType"`
				} `json:"data"`
			}
			if json.Unmarshal(line, &envelope) == nil {
				received[envelope.Data.BaseType]++
			}
		}
		mu.Unlock()
		_, _ = fmt.Fprintf(w, `{"itemsReceived":%d,"itemsAccepted":%d,"errors":[]}`, len(lines), len(lines))
	}))
	defer srv.Close()

	cfg := createDefaultConfig().(*Config)
	cfg.ConnectionString = configopaque.String("InstrumentationKey=00000000-0000-0000-0000-000000000000;IngestionEndpoint=" + srv.URL + "/")
	cfg.ShutdownTimeout = 10 * time.Second
	queue := cfg.QueueSettings.Get()
	require.True(t, queue.Batch.HasValue(), "batching should be enabled by default")
	// Keep both requests in their batches until shutdown.
	queue.Batch.Get().FlushTimeout = time.Minute

	f := NewFactory()
	set := exportertest.NewNopSettings(metadata.Type)
	set.ID = component.NewIDWithName(metadata.Type, "shared")
	traces, err := f.CreateTraces(t.Context(), set, cfg)
	require.NoError(t, err)
	logs, err := f.CreateLogs(t.Context(), set, cfg)
	require.NoError(t, err)
	host := componenttest.NewNopHost()
	require.NoError(t, traces.Start(t.Context(), host))
	require.NoError(t, logs.Start(t.Context(), host))

	td := ptrace.NewTraces()
	getDefaultInternalSpan().CopyTo(td.ResourceSpans().AppendEmpty().ScopeSpans().AppendEmpty().Spans().AppendEmpty())
	require.NoError(t, traces.ConsumeTraces(t.Context(), td))
	ld := plog.NewLogs()
	ld.ResourceLogs().AppendEmpty().ScopeLogs().AppendEmpty().LogRecords().AppendEmpty().Body().SetStr("message")
	require.NoError(t, logs.ConsumeLogs(t.Context(), ld))

	require.NoError(t, traces.Shutdown(t.Context()))
	require.NoError(t, logs.Shutdown(t.Context()))

	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, map[string]int{"RemoteDependencyData": 1, "MessageData": 1}, received)
}
