// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package statsdreceiver

import (
	"context"
	"errors"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componentstatus"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/config/confignet"
	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/receiver/receivertest"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/sdk/metric/metricdata/metricdatatest"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/common/testutil"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/statsdreceiver/internal/metadata"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/statsdreceiver/internal/metadatatest"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/statsdreceiver/internal/transport/client"
)

func Test_statsdreceiver_Start(t *testing.T) {
	type args struct {
		config       Config
		nextConsumer consumer.Metrics
	}
	tests := []struct {
		name    string
		args    args
		wantErr error
	}{
		{
			name: "unsupported transport",
			args: args{
				config: Config{
					NetAddr: confignet.AddrConfig{
						Endpoint:  "localhost:8125",
						Transport: "unknown",
					},
				},
				nextConsumer: consumertest.NewNop(),
			},
			wantErr: errors.New("unsupported transport \"unknown\""),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			receiver, err := newReceiver(receivertest.NewNopSettings(metadata.Type), tt.args.config, tt.args.nextConsumer)
			require.NoError(t, err)
			err = receiver.Start(t.Context(), componenttest.NewNopHost())
			assert.Equal(t, tt.wantErr, err)

			assert.NoError(t, receiver.Shutdown(t.Context()))
		})
	}
}

func TestStatsdReceiver_ShutdownBeforeStart(t *testing.T) {
	ctx := t.Context()
	cfg := createDefaultConfig().(*Config)
	nextConsumer := consumertest.NewNop()
	rcv, err := newReceiver(receivertest.NewNopSettings(metadata.Type), *cfg, nextConsumer)
	assert.NoError(t, err)
	r := rcv.(*statsdReceiver)
	assert.NoError(t, r.Shutdown(ctx))
}

type statusRecordingHost struct {
	component.Host
	events chan *componentstatus.Event
}

func (h *statusRecordingHost) Report(ev *componentstatus.Event) {
	h.events <- ev
}

// The collector delivers fatal errors on an unbuffered channel nobody reads during shutdown, so reporting one hangs.
func TestStatsdReceiver_TCPShutdownReportsNoFatalError(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.NetAddr = confignet.AddrConfig{
		Endpoint:  testutil.GetAvailableLocalNetworkAddress(t, "tcp"),
		Transport: confignet.TransportTypeTCP,
	}
	rcv, err := newReceiver(receivertest.NewNopSettings(metadata.Type), *cfg, consumertest.NewNop())
	require.NoError(t, err)
	host := &statusRecordingHost{Host: componenttest.NewNopHost(), events: make(chan *componentstatus.Event, 1)}
	require.NoError(t, rcv.Start(t.Context(), host))

	require.NoError(t, rcv.Shutdown(t.Context()))
	select {
	case ev := <-host.events:
		t.Fatalf("unexpected status reported on shutdown: %v %v", ev.Status(), ev.Err())
	case <-time.After(100 * time.Millisecond):
	}
}

func TestStatsdReceiver_ParseCounts(t *testing.T) {
	tel := componenttest.NewTelemetry()
	t.Cleanup(func() { require.NoError(t, tel.Shutdown(context.WithoutCancel(t.Context()))) })
	addr := testutil.GetAvailableLocalNetworkAddress(t, "udp")
	cfg := createDefaultConfig().(*Config)
	cfg.NetAddr.Endpoint = addr
	cfg.AggregationInterval = 500 * time.Millisecond
	rcv, err := newReceiver(metadatatest.NewSettings(tel), *cfg, consumertest.NewNop())
	require.NoError(t, err)
	require.NoError(t, rcv.Start(t.Context(), componenttest.NewNopHost()))
	t.Cleanup(func() { assert.NoError(t, rcv.Shutdown(context.WithoutCancel(t.Context()))) })

	statsdClient, err := client.NewStatsD("udp", addr)
	require.NoError(t, err)
	for range 150 {
		require.NoError(t, statsdClient.SendMetric(client.Metric{Name: "bad", Value: "not-a-number", Type: "ms"}))
	}
	for range 3 {
		require.NoError(t, statsdClient.SendMetric(client.Metric{Name: "good", Value: "1", Type: "c"}))
	}

	assert.Eventually(t, func() bool {
		got, err := tel.GetMetric("otelcol_receiver_received_statsd_metrics")
		if err != nil {
			return false
		}
		var total int64
		for _, dp := range got.Data.(metricdata.Sum[int64]).DataPoints {
			total += dp.Value
		}
		return total == 153
	}, 5*time.Second, 100*time.Millisecond)

	receiverAttr := attribute.String("receiver", "statsd")
	metadatatest.AssertEqualReceiverReceivedStatsdMetrics(t, tel, []metricdata.DataPoint[int64]{
		{Attributes: attribute.NewSet(receiverAttr, attribute.String("parse_success", "false")), Value: 150},
		{Attributes: attribute.NewSet(receiverAttr, attribute.String("parse_success", "true")), Value: 3},
	}, metricdatatest.IgnoreTimestamp())
}

func TestStatsdReceiver_Flush(t *testing.T) {
	ctx := t.Context()
	cfg := createDefaultConfig().(*Config)
	nextConsumer := consumertest.NewNop()
	rcv, err := newReceiver(receivertest.NewNopSettings(metadata.Type), *cfg, nextConsumer)
	assert.NoError(t, err)
	r := rcv.(*statsdReceiver)
	metrics := pmetric.NewMetrics()
	assert.NoError(t, r.Flush(ctx, metrics, nextConsumer))
	assert.NoError(t, r.Start(ctx, componenttest.NewNopHost()))
	assert.NoError(t, r.Shutdown(ctx))
}

func Test_statsdreceiver_EndToEnd(t *testing.T) {
	tests := []struct {
		name     string
		addr     string
		configFn func() *Config
		clientFn func(t *testing.T, addr string) *client.StatsD
	}{
		{
			name: "default_config with 4s interval",
			addr: testutil.GetAvailableLocalNetworkAddress(t, "udp"),
			configFn: func() *Config {
				return &Config{
					NetAddr: confignet.AddrConfig{
						Endpoint:  defaultBindEndpoint,
						Transport: confignet.TransportTypeUDP,
					},
					SocketPermissions:   defaultSocketPermissions,
					AggregationInterval: 4 * time.Second,
				}
			},
			clientFn: func(t *testing.T, addr string) *client.StatsD {
				c, err := client.NewStatsD("udp", addr)
				require.NoError(t, err)
				return c
			},
		},
		{
			name: "UDS server with 4s interval",
			addr: "/tmp/statsd_test.sock",
			configFn: func() *Config {
				return &Config{
					NetAddr: confignet.AddrConfig{
						Endpoint:  "/tmp/statsd_test.sock",
						Transport: confignet.TransportTypeUnixgram,
					},
					SocketPermissions:   defaultSocketPermissions,
					AggregationInterval: 4 * time.Second,
				}
			},
			clientFn: func(t *testing.T, addr string) *client.StatsD {
				c, err := client.NewStatsD("unixgram", addr)
				require.NoError(t, err)
				return c
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := tt.configFn()
			if runtime.GOOS == "windows" && (cfg.NetAddr.Transport == confignet.TransportTypeUnix || cfg.NetAddr.Transport == confignet.TransportTypeUnixgram || cfg.NetAddr.Transport == confignet.TransportTypeUnixPacket) {
				t.Skip("skipping UDS test on windows")
			}
			cfg.NetAddr.Endpoint = tt.addr
			sink := new(consumertest.MetricsSink)
			rcv, err := newReceiver(receivertest.NewNopSettings(metadata.Type), *cfg, sink)
			require.NoError(t, err)
			r := rcv.(*statsdReceiver)

			require.NoError(t, r.Start(t.Context(), componenttest.NewNopHost()))
			defer func() {
				assert.NoError(t, r.Shutdown(t.Context()))
			}()

			statsdClient := tt.clientFn(t, tt.addr)

			statsdMetric := client.Metric{
				Name:  "test.metric",
				Value: "42",
				Type:  "c",
			}
			err = statsdClient.SendMetric(statsdMetric)
			require.NoError(t, err)

			time.Sleep(5 * time.Second)
			mdd := sink.AllMetrics()
			require.Len(t, mdd, 1)
			require.Equal(t, 1, mdd[0].ResourceMetrics().Len())
			require.Equal(t, 1, mdd[0].ResourceMetrics().At(0).ScopeMetrics().Len())
			require.Equal(t, 1, mdd[0].ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().Len())
			metric := mdd[0].ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0)
			assert.Equal(t, statsdMetric.Name, metric.Name())
			assert.Equal(t, pmetric.MetricTypeSum, metric.Type())
			require.Equal(t, 1, metric.Sum().DataPoints().Len())
			assert.NotEqual(t, 0, metric.Sum().DataPoints().At(0).Timestamp())
			assert.NotEqual(t, 0, metric.Sum().DataPoints().At(0).StartTimestamp())
			assert.Less(t, metric.Sum().DataPoints().At(0).StartTimestamp(), metric.Sum().DataPoints().At(0).Timestamp())

			// Send the same metric again to ensure that the timestamps of successive data points
			// are aligned.
			statsdMetric.Value = "43"
			err = statsdClient.SendMetric(statsdMetric)
			require.NoError(t, err)

			time.Sleep(5 * time.Second)
			mddAfter := sink.AllMetrics()
			require.Len(t, mddAfter, 2)
			metricAfter := mddAfter[1].ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0)
			require.Equal(t, metric.Sum().DataPoints().At(0).Timestamp(), metricAfter.Sum().DataPoints().At(0).StartTimestamp())
		})
	}
}
