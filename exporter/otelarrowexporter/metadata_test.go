// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0
package otelarrowexporter

import (
	"context"
	"fmt"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/client"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/config/configgrpc"
	"go.opentelemetry.io/collector/config/configoptional"
	"go.opentelemetry.io/collector/config/configtls"
	"go.opentelemetry.io/collector/consumer/consumererror"
	"go.opentelemetry.io/collector/exporter/exportertest"

	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/otelarrowexporter/internal/metadata"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/otelarrow/testdata"
)

func TestSendTracesWithMetadata(t *testing.T) {
	// Start an OTel-Arrow receiver.
	ln, err := net.Listen("tcp", "localhost:")
	require.NoError(t, err, "Failed to find an available address to run the gRPC server: %v", err)
	rcv, err := otelArrowTracesReceiverOnGRPCServer(ln, false)
	rcv.hasMetadata = true
	rcv.spanCountByMetadata = make(map[string]int)

	rcv.start()
	require.NoError(t, err, "Failed to start mock OTLP receiver")
	// Also closes the connection.
	defer rcv.srv.GracefulStop()

	// Start an OTLP exporter and point to the receiver.
	factory := NewFactory()
	cfg := createDefaultConfig().(*Config)
	cfg.ClientConfig = configgrpc.ClientConfig{
		Endpoint: ln.Addr().String(),
		TLS: configtls.ClientConfig{
			Insecure: true,
		},
	}
	cfg.Arrow.Get().MaxStreamLifetime = 100 * time.Second
	cfg.QueueSettings = configoptional.Default(*cfg.QueueSettings.Get())

	cfg.MetadataCardinalityLimit = 10
	cfg.MetadataKeys = []string{"key1", "key2"}
	set := exportertest.NewNopSettings(metadata.Type)
	set.BuildInfo.Description = "Collector"
	set.BuildInfo.Version = "1.2.3test"
	bg := t.Context()
	exp, err := factory.CreateTraces(bg, set, cfg)
	require.NoError(t, err)
	require.NotNil(t, exp)
	defer func() {
		assert.NoError(t, exp.Shutdown(t.Context()))
	}()

	host := componenttest.NewNopHost()

	assert.NoError(t, exp.Start(t.Context(), host))

	// Ensure that initially there is no data in the receiver.
	assert.EqualValues(t, 0, rcv.requestCount.Load())

	callCtxs := []context.Context{
		client.NewContext(t.Context(), client.Info{
			Metadata: client.NewMetadata(map[string][]string{
				"key1": {"first"},
				"key2": {"second"},
			}),
		}),
		client.NewContext(t.Context(), client.Info{
			Metadata: client.NewMetadata(map[string][]string{
				"key1": {"third"},
				"key2": {"fourth"},
			}),
		}),
	}

	expectByContext := make([]int, len(callCtxs))

	requestCount := 3
	spansPerRequest := 33
	var wg sync.WaitGroup
	wg.Add(requestCount)
	for requestNum := range requestCount {
		td := testdata.GenerateTraces(spansPerRequest)
		spans := td.ResourceSpans().At(0).ScopeSpans().At(0).Spans()
		for spanIndex := range spansPerRequest {
			spans.At(spanIndex).SetName(fmt.Sprintf("%d-%d", requestNum, spanIndex))
		}

		num := requestNum % len(callCtxs)
		expectByContext[num] += spansPerRequest
		go func(n int) {
			defer wg.Done()
			assert.NoError(t, exp.ConsumeTraces(callCtxs[n], td))
		}(num)
	}
	wg.Wait()

	rcv.mux.Lock()
	defer rcv.mux.Unlock()

	assert.Equal(t, rcv.requestCount.Load(), int32(requestCount))
	assert.Equal(t, rcv.totalItems.Load(), int32(requestCount*spansPerRequest))
	assert.Len(t, rcv.spanCountByMetadata, len(callCtxs))

	for idx, ctx := range callCtxs {
		md := client.FromContext(ctx).Metadata
		key := fmt.Sprintf("%s|%s", md.Get("key1"), md.Get("key2"))
		require.Equal(t, expectByContext[idx], rcv.spanCountByMetadata[key])
	}
}

func TestDuplicateMetadataKeys(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.MetadataKeys = []string{"myTOKEN", "mytoken"}
	err := cfg.Validate()
	require.ErrorContains(t, err, "duplicate")
	require.ErrorContains(t, err, "mytoken")
}

func TestMetadataExporterCardinalityLimit(t *testing.T) {
	const cardLimit = 10
	// Start an OTel-Arrow receiver.
	ln, err := net.Listen("tcp", "localhost:")
	require.NoError(t, err, "Failed to find an available address to run the gRPC server: %v", err)
	rcv, err := otelArrowTracesReceiverOnGRPCServer(ln, false)
	rcv.hasMetadata = true
	rcv.spanCountByMetadata = make(map[string]int)

	rcv.start()
	require.NoError(t, err, "Failed to start mock OTLP receiver")
	// Also closes the connection.
	defer rcv.srv.GracefulStop()

	// Start an OTLP exporter and point to the receiver.
	factory := NewFactory()
	cfg := createDefaultConfig().(*Config)
	cfg.ClientConfig = configgrpc.ClientConfig{
		Endpoint: ln.Addr().String(),
		TLS: configtls.ClientConfig{
			Insecure: true,
		},
	}
	cfg.Arrow.Get().MaxStreamLifetime = 100 * time.Second

	// disable queue settings to allow for error backpropagation.
	cfg.QueueSettings = configoptional.Default(*cfg.QueueSettings.Get())

	cfg.MetadataCardinalityLimit = cardLimit
	cfg.MetadataKeys = []string{"key1", "key2"}
	set := exportertest.NewNopSettings(metadata.Type)
	bg := t.Context()
	exp, err := factory.CreateTraces(bg, set, cfg)
	require.NoError(t, err)
	require.NotNil(t, exp)
	defer func() {
		assert.NoError(t, exp.Shutdown(t.Context()))
	}()

	host := componenttest.NewNopHost()

	assert.NoError(t, exp.Start(t.Context(), host))

	// Ensure that initially there is no data in the receiver.
	assert.EqualValues(t, 0, rcv.requestCount.Load())

	for requestNum := range cardLimit {
		td := testdata.GenerateTraces(1)
		ctx := client.NewContext(bg, client.Info{
			Metadata: client.NewMetadata(map[string][]string{
				"key1": {fmt.Sprint(requestNum)},
				"key2": {fmt.Sprint(requestNum)},
			}),
		})

		assert.NoError(t, exp.ConsumeTraces(ctx, td))
	}

	td := testdata.GenerateTraces(1)
	ctx := client.NewContext(bg, client.Info{
		Metadata: client.NewMetadata(map[string][]string{
			"key1": {"limit_exceeded"},
			"key2": {"limit_exceeded"},
		}),
	})

	// above the metadata cardinality limit.
	err = exp.ConsumeTraces(ctx, td)
	require.Error(t, err)
	assert.True(t, consumererror.IsPermanent(err))
	assert.ErrorContains(t, err, "too many")

	assert.Eventually(t, func() bool {
		return rcv.requestCount.Load() == int32(cardLimit)
	}, 1*time.Second, 5*time.Millisecond)
	assert.Eventually(t, func() bool {
		return rcv.totalItems.Load() == int32(cardLimit)
	}, 1*time.Second, 5*time.Millisecond)

	require.Len(t, rcv.spanCountByMetadata, cardLimit)
}

func TestSendTracesWithMetadataQueueBatching(t *testing.T) {
	ln, err := net.Listen("tcp", "localhost:")
	require.NoError(t, err, "Failed to find an available address to run the gRPC server: %v", err)
	rcv, err := otelArrowTracesReceiverOnGRPCServer(ln, false)
	rcv.hasMetadata = true
	rcv.spanCountByMetadata = make(map[string]int)

	rcv.start()
	require.NoError(t, err, "Failed to start mock OTLP receiver")
	defer rcv.srv.GracefulStop()

	factory := NewFactory()
	cfg := createDefaultConfig().(*Config)
	cfg.ClientConfig = configgrpc.ClientConfig{
		Endpoint: ln.Addr().String(),
		TLS: configtls.ClientConfig{
			Insecure: true,
		},
	}
	cfg.Arrow.MaxStreamLifetime = 100 * time.Second
	// Keep QueueSettings and Batch enabled with a short flush timeout for fast testing.
	batch := cfg.QueueSettings.Get().Batch.Get()
	batch.FlushTimeout = 20 * time.Millisecond
	batch.MinSize = 100

	cfg.MetadataCardinalityLimit = 10
	cfg.MetadataKeys = []string{"key1", "key2"}
	set := exportertest.NewNopSettings(metadata.Type)
	set.BuildInfo.Description = "Collector"
	set.BuildInfo.Version = "1.2.3test"
	exp, err := factory.CreateTraces(t.Context(), set, cfg)
	require.NoError(t, err)
	require.NotNil(t, exp)
	defer func() {
		assert.NoError(t, exp.Shutdown(t.Context()))
	}()

	require.NoError(t, exp.Start(t.Context(), componenttest.NewNopHost()))

	callCtxs := []context.Context{
		client.NewContext(t.Context(), client.Info{
			Metadata: client.NewMetadata(map[string][]string{
				"key1": {"first"},
				"key2": {"second"},
			}),
		}),
		client.NewContext(t.Context(), client.Info{
			Metadata: client.NewMetadata(map[string][]string{
				"key1": {"third"},
				"key2": {"fourth"},
			}),
		}),
	}

	const spansPerRequest = 10
	for _, ctx := range callCtxs {
		require.NoError(t, exp.ConsumeTraces(ctx, testdata.GenerateTraces(spansPerRequest)))
	}

	assert.Eventually(t, func() bool {
		return rcv.totalItems.Load() == int32(len(callCtxs)*spansPerRequest)
	}, 2*time.Second, 10*time.Millisecond)

	rcv.mux.Lock()
	defer rcv.mux.Unlock()

	assert.Len(t, rcv.spanCountByMetadata, len(callCtxs))
	for _, ctx := range callCtxs {
		md := client.FromContext(ctx).Metadata
		key := fmt.Sprintf("%s|%s", md.Get("key1"), md.Get("key2"))
		require.Equal(t, spansPerRequest, rcv.spanCountByMetadata[key])
	}
}
