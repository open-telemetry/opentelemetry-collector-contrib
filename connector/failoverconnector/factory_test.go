// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package failoverconnector

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"go.opentelemetry.io/collector/connector"
	"go.opentelemetry.io/collector/connector/connectortest"
	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/pipeline"

	"github.com/open-telemetry/opentelemetry-collector-contrib/connector/failoverconnector/internal/metadata"
)

func TestNewFactory(t *testing.T) {
	traces0 := pipeline.NewIDWithName(pipeline.SignalTraces, "0")
	traces1 := pipeline.NewIDWithName(pipeline.SignalTraces, "1")
	traces2 := pipeline.NewIDWithName(pipeline.SignalTraces, "2")
	cfg := &Config{
		PipelinePriority: [][]pipeline.ID{{traces0, traces1}, {traces2}},
		RetryInterval:    5 * time.Minute,
	}

	router := connector.NewTracesRouter(map[pipeline.ID]consumer.Traces{
		traces0: consumertest.NewNop(),
		traces1: consumertest.NewNop(),
		traces2: consumertest.NewNop(),
	})

	conn, err := NewFactory().CreateTracesToTraces(t.Context(),
		connectortest.NewNopSettings(metadata.Type), cfg, router.(consumer.Traces))
	defer func() {
		assert.NoError(t, conn.Shutdown(t.Context()))
	}()

	assert.NoError(t, err)
	assert.NotNil(t, conn)
}

func TestFactoryRejectsNonRouterConsumer(t *testing.T) {
	factory := NewFactory()
	set := connectortest.NewNopSettings(metadata.Type)
	next := consumertest.NewNop()
	configFor := func(signal pipeline.Signal) *Config {
		return &Config{
			PipelinePriority: [][]pipeline.ID{{pipeline.NewID(signal)}},
			RetryInterval:    time.Minute,
		}
	}

	// Check the interface itself so a typed nil pointer cannot pass as a nil connector.
	t.Run("traces", func(t *testing.T) {
		conn, err := factory.CreateTracesToTraces(t.Context(), set, configFor(pipeline.SignalTraces), next)
		assert.ErrorContains(t, err, "TracesRouter")
		if conn != nil {
			t.Errorf("expected a nil connector, got %T", conn)
		}
	})
	t.Run("metrics", func(t *testing.T) {
		conn, err := factory.CreateMetricsToMetrics(t.Context(), set, configFor(pipeline.SignalMetrics), next)
		assert.ErrorContains(t, err, "MetricsRouter")
		if conn != nil {
			t.Errorf("expected a nil connector, got %T", conn)
		}
	})
	t.Run("logs", func(t *testing.T) {
		conn, err := factory.CreateLogsToLogs(t.Context(), set, configFor(pipeline.SignalLogs), next)
		assert.ErrorContains(t, err, "LogsRouter")
		if conn != nil {
			t.Errorf("expected a nil connector, got %T", conn)
		}
	})
}
