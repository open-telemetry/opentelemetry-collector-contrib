// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package grafanacloudconnector

import (
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/consumer/consumertest"
)

// TestFlushDoesNotDropHostsAddedConcurrently checks that a host recorded while
// a flush is in progress is reported in this flush or the next one.
func TestFlushDoesNotDropHostsAddedConcurrently(t *testing.T) {
	sink := &consumertest.MetricsSink{}
	c, err := newConnector(componenttest.NewNopTelemetrySettings().Logger, componenttest.NewNopTelemetrySettings(), createDefaultConfig())
	require.NoError(t, err)
	c.metricsConsumer = sink

	const hosts = 20000
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := range hosts {
			c.hostMetrics.add(strconv.Itoa(i))
		}
	}()
	for flushing := true; flushing; {
		select {
		case <-done:
			flushing = false
		default:
		}
		require.NoError(t, c.flush(t.Context()))
	}

	seen := map[string]struct{}{}
	for _, md := range sink.AllMetrics() {
		dps := md.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Gauge().DataPoints()
		for i := 0; i < dps.Len(); i++ {
			v, _ := dps.At(i).Attributes().Get(hostIdentifierAttr)
			seen[v.Str()] = struct{}{}
		}
	}
	assert.Len(t, seen, hosts, "hosts reported across flushes")
}
