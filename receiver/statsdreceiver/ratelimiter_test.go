// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package statsdreceiver

import (
	"context"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/config/confignet"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/receiver/receivertest"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/sdk/metric/metricdata/metricdatatest"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/statsdreceiver/internal/metadata"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/statsdreceiver/internal/metadatatest"
)

func TestNewClientLimiterDisabled(t *testing.T) {
	assert.Nil(t, newClientLimiter(RateLimitConfig{MaxLinesPerSecond: 0}))
	assert.Nil(t, newClientLimiter(RateLimitConfig{MaxLinesPerSecond: -1}))
}

func TestRateLimitConfigValidation(t *testing.T) {
	base := func() *Config {
		return createDefaultConfig().(*Config)
	}

	c := base()
	c.RateLimit.MaxLinesPerSecond = -1
	assert.ErrorContains(t, c.Validate(), "rate_limit.max_lines_per_second")

	c = base()
	c.RateLimit.Burst = -1
	assert.ErrorContains(t, c.Validate(), "rate_limit.burst")

	c = base()
	c.RateLimit.MaxClients = -1
	assert.ErrorContains(t, c.Validate(), "rate_limit.max_clients")

	c = base()
	c.RateLimit.ClientTTL = -time.Second
	assert.ErrorContains(t, c.Validate(), "rate_limit.client_ttl")

	for _, bad := range []string{"k8s.pod.ip:", "a,b", "a|b", "#k8s.pod.ip"} {
		c = base()
		c.RateLimit.KeyTag = bad
		assert.ErrorContains(t, c.Validate(), "rate_limit.key_tag")
	}

	c = base()
	c.RateLimit = RateLimitConfig{
		MaxLinesPerSecond: 1000,
		Burst:             2000,
		KeyTag:            "k8s.pod.ip",
		Enforce:           true,
		MaxClients:        1024,
		ClientTTL:         time.Minute,
	}
	assert.NoError(t, c.Validate())
}

func TestClientLimiterLogOnlyAndEnforce(t *testing.T) {
	addr := &net.UDPAddr{IP: net.ParseIP("10.0.0.1"), Port: 12345}
	now := time.Unix(1000, 0)

	for _, tc := range []struct {
		name        string
		enforce     bool
		wantForward bool
	}{
		{name: "log_only", enforce: false, wantForward: true},
		{name: "enforce", enforce: true, wantForward: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lim := newClientLimiter(RateLimitConfig{
				MaxLinesPerSecond: 10,
				Burst:             3,
				Enforce:           tc.enforce,
			})
			require.NotNil(t, lim)

			for range 3 {
				assert.True(t, lim.allow(now, "m:1|c", addr))
			}
			for range 2 {
				assert.Equal(t, tc.wantForward, lim.allow(now, "m:1|c", addr))
			}

			summary := lim.flush(now)
			assert.Equal(t, int64(2), summary.totalExceeded)
			assert.Equal(t, int64(0), summary.overflowExceeded)
			assert.Equal(t, 1, summary.offendingClients)
			assert.Equal(t, []clientOffender{{key: "10.0.0.1", count: 2}}, summary.topClients)

			empty := lim.flush(now)
			assert.Zero(t, empty.totalExceeded)
		})
	}
}

func TestClientLimiterPerClientIsolationAndRefill(t *testing.T) {
	now := time.Unix(1000, 0)
	lim := newClientLimiter(RateLimitConfig{
		MaxLinesPerSecond: 10,
		Burst:             2,
		Enforce:           true,
	})
	addrA := &net.UDPAddr{IP: net.ParseIP("10.0.0.1"), Port: 1000}
	addrB := &net.UDPAddr{IP: net.ParseIP("10.0.0.2"), Port: 2000}

	assert.True(t, lim.allow(now, "a:1|c", addrA))
	assert.True(t, lim.allow(now, "a:1|c", addrA))
	assert.False(t, lim.allow(now, "a:1|c", addrA))

	assert.True(t, lim.allow(now, "b:1|c", addrB))

	now = now.Add(200 * time.Millisecond)
	assert.True(t, lim.allow(now, "a:1|c", addrA))
	assert.True(t, lim.allow(now, "a:1|c", addrA))
	assert.False(t, lim.allow(now, "a:1|c", addrA))
}

func TestClientLimiterKeyTagExtraction(t *testing.T) {
	assert.Equal(t, "10.1.2.3", extractTagValue("a:1|c|#k8s.pod.ip:10.1.2.3", "k8s.pod.ip"))
	assert.Equal(t, "10.1.2.3", extractTagValue("a:1|c|#env:prod,k8s.pod.ip:10.1.2.3,svc:api", "k8s.pod.ip"))
	assert.Equal(t, "10.1.2.3", extractTagValue("a:1|c|#env:prod|#k8s.pod.ip:10.1.2.3", "k8s.pod.ip"))
	assert.Equal(t, "10.1.2.3", extractTagValue("a:1|c|#k8s.pod.ip:,k8s.pod.ip:10.1.2.3", "k8s.pod.ip"))
	assert.Empty(t, extractTagValue("a:1|c|#k8s.pod.ip:", "k8s.pod.ip"))
	assert.Empty(t, extractTagValue("a:1|c|#env:prod", "k8s.pod.ip"))
	assert.Empty(t, extractTagValue("a:1|c", "k8s.pod.ip"))

	now := time.Unix(1000, 0)
	lim := newClientLimiter(RateLimitConfig{
		MaxLinesPerSecond: 1,
		Burst:             1,
		KeyTag:            "k8s.pod.ip",
		Enforce:           true,
	})
	proxyAddr := &net.UnixAddr{Name: "", Net: "unixgram"}

	assert.True(t, lim.allow(now, "a:1|c|#k8s.pod.ip:10.0.0.1", proxyAddr))
	assert.False(t, lim.allow(now, "a:1|c|#k8s.pod.ip:10.0.0.1", proxyAddr))
	assert.True(t, lim.allow(now, "a:1|c|#k8s.pod.ip:10.0.0.2", proxyAddr))

	oversized := "a:1|c|#k8s.pod.ip:" + strings.Repeat("x", maxTagKeyLength+1)
	assert.True(t, lim.allow(now, oversized, proxyAddr))
	assert.False(t, lim.allow(now, oversized, proxyAddr))
	assert.Equal(t, 2, lim.trackedCount())
}

func TestClientLimiterMaxClientsOverflowAndInlineSweep(t *testing.T) {
	now := time.Unix(1000, 0)
	lim := newClientLimiter(RateLimitConfig{
		MaxLinesPerSecond: 1,
		Burst:             1,
		Enforce:           true,
		MaxClients:        2,
		ClientTTL:         2 * time.Second,
	})
	addr1 := &net.UDPAddr{IP: net.ParseIP("10.0.0.1"), Port: 1}
	addr2 := &net.UDPAddr{IP: net.ParseIP("10.0.0.2"), Port: 2}
	addr3 := &net.UDPAddr{IP: net.ParseIP("10.0.0.3"), Port: 3}

	assert.True(t, lim.allow(now, "m:1|c", addr1))
	assert.False(t, lim.allow(now, "m:1|c", addr1))
	assert.True(t, lim.allow(now, "m:1|c", addr2))

	assert.True(t, lim.allow(now, "m:1|c", addr3))
	assert.False(t, lim.allow(now, "m:1|c", addr3))

	now = now.Add(3 * time.Second)
	assert.True(t, lim.allow(now, "m:1|c", addr3))
	assert.Equal(t, 1, lim.trackedCount())

	summary := lim.flush(now)
	assert.Equal(t, int64(2), summary.totalExceeded)
	assert.Equal(t, int64(2), summary.overflowExceeded)
	assert.Zero(t, summary.offendingClients)
}

func TestReceiverRateLimitEnforceAndLogOnly(t *testing.T) {
	for _, tc := range []struct {
		name       string
		enforce    bool
		wantAction string
		wantCount  int64
	}{
		{name: "log_only", enforce: false, wantAction: "logged", wantCount: 5},
		{name: "enforce", enforce: true, wantAction: "dropped", wantCount: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tel := componenttest.NewTelemetry()
			t.Cleanup(func() { require.NoError(t, tel.Shutdown(context.WithoutCancel(t.Context()))) })

			core, logs := observer.New(zap.InfoLevel)
			set := receivertest.NewNopSettings(metadata.Type)
			set.TelemetrySettings = tel.NewTelemetrySettings()
			set.Logger = zap.New(core)

			addr := findAvailableUDPAddr(t)
			cfg := createDefaultConfig().(*Config)
			cfg.NetAddr = confignet.AddrConfig{
				Endpoint:  addr,
				Transport: confignet.TransportTypeUDP,
			}
			cfg.AggregationInterval = 100 * time.Millisecond
			cfg.RateLimit = RateLimitConfig{
				MaxLinesPerSecond: 2,
				Burst:             2,
				Enforce:           tc.enforce,
			}

			sink := new(consumertest.MetricsSink)
			rcv, err := newReceiver(set, *cfg, sink)
			require.NoError(t, err)
			require.NoError(t, rcv.Start(t.Context(), componenttest.NewNopHost()))
			t.Cleanup(func() {
				require.NoError(t, rcv.Shutdown(t.Context()))
			})

			conn, err := net.Dial("udp", addr)
			require.NoError(t, err)
			t.Cleanup(func() { _ = conn.Close() })

			payload := strings.Repeat("test.counter:1|c\n", 5)
			_, err = conn.Write([]byte(payload))
			require.NoError(t, err)

			require.Eventually(t, func() bool {
				return sink.DataPointCount() > 0 && logs.FilterMessage("statsd rate limit exceeded").Len() > 0
			}, 3*time.Second, 20*time.Millisecond)

			assert.Equal(t, tc.wantCount, sumCounter(sink, "test.counter"))

			entries := logs.FilterMessage("statsd rate limit exceeded").All()
			require.NotEmpty(t, entries)
			assert.Equal(t, tc.enforce, entries[0].ContextMap()["enforced"])
			assert.Equal(t, int64(3), entries[0].ContextMap()["exceeded_lines"])

			metadatatest.AssertEqualReceiverStatsdRateLimitedMetrics(
				t,
				tel,
				[]metricdata.DataPoint[int64]{
					{
						Attributes: attribute.NewSet(
							attribute.String("receiver", set.ID.String()),
							attribute.String("action", tc.wantAction),
						),
						Value: 3,
					},
				},
				metricdatatest.IgnoreTimestamp(),
			)
		})
	}
}

func TestReceiverRateLimitRefillsAtLowRate(t *testing.T) {
	addr := findAvailableUDPAddr(t)
	cfg := createDefaultConfig().(*Config)
	cfg.NetAddr = confignet.AddrConfig{
		Endpoint:  addr,
		Transport: confignet.TransportTypeUDP,
	}
	cfg.AggregationInterval = 100 * time.Millisecond
	cfg.RateLimit = RateLimitConfig{
		MaxLinesPerSecond: 20,
		Burst:             2,
		Enforce:           true,
	}

	sink := new(consumertest.MetricsSink)
	rcv, err := newReceiver(receivertest.NewNopSettings(metadata.Type), *cfg, sink)
	require.NoError(t, err)
	require.NoError(t, rcv.Start(t.Context(), componenttest.NewNopHost()))
	t.Cleanup(func() {
		require.NoError(t, rcv.Shutdown(t.Context()))
	})

	conn, err := net.Dial("udp", addr)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })

	for range 4 {
		_, err = conn.Write([]byte("refill.counter:1|c"))
		require.NoError(t, err)
		time.Sleep(60 * time.Millisecond)
	}

	require.Eventually(t, func() bool {
		return sumCounter(sink, "refill.counter") == 4
	}, 3*time.Second, 20*time.Millisecond)
}

func sumCounter(sink *consumertest.MetricsSink, name string) int64 {
	var total int64
	for _, md := range sink.AllMetrics() {
		for i := 0; i < md.ResourceMetrics().Len(); i++ {
			rm := md.ResourceMetrics().At(i)
			for j := 0; j < rm.ScopeMetrics().Len(); j++ {
				sm := rm.ScopeMetrics().At(j)
				for k := 0; k < sm.Metrics().Len(); k++ {
					m := sm.Metrics().At(k)
					if m.Name() == name {
						for l := 0; l < m.Sum().DataPoints().Len(); l++ {
							total += m.Sum().DataPoints().At(l).IntValue()
						}
					}
				}
			}
		}
	}
	return total
}

func findAvailableUDPAddr(t *testing.T) string {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := pc.LocalAddr().String()
	require.NoError(t, pc.Close())
	return addr
}

func BenchmarkClientLimiterHotPath(b *testing.B) {
	udpAddr := &net.UDPAddr{IP: net.ParseIP("10.0.0.1"), Port: 12345}

	b.Run("by_ip", func(b *testing.B) {
		lim := newClientLimiter(RateLimitConfig{
			MaxLinesPerSecond: 1_000_000,
			Burst:             1_000_000,
			Enforce:           true,
		})
		lim.allow(time.Now(), "service.req:1|c", udpAddr)

		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			lim.allow(time.Now(), "service.req:1|c", udpAddr)
		}
	})

	b.Run("by_key_tag", func(b *testing.B) {
		lim := newClientLimiter(RateLimitConfig{
			MaxLinesPerSecond: 1_000_000,
			Burst:             1_000_000,
			KeyTag:            "k8s.pod.ip",
			Enforce:           true,
		})
		raw := "service.req:1|c|#env:prod,k8s.pod.ip:10.0.0.1"
		lim.allow(time.Now(), raw, nil)

		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			lim.allow(time.Now(), raw, nil)
		}
	})
}
