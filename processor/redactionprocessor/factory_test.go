// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package redactionprocessor

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/processor/processortest"

	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/redactionprocessor/internal/metadata"
)

func TestDefaultConfiguration(t *testing.T) {
	c, ok := createDefaultConfig().(*Config)
	require.True(t, ok)
	assert.Empty(t, c.AllowedKeys)
	assert.Empty(t, c.BlockedValues)
	assert.Empty(t, c.AllowedValues)
	assert.Empty(t, c.BlockedKeyPatterns)
	assert.Empty(t, c.HashFunction)
}

func TestCreateTestProcessor(t *testing.T) {
	cfg := &Config{}

	tp, err := createTracesProcessor(t.Context(), processortest.NewNopSettings(metadata.Type), cfg, consumertest.NewNop())
	assert.NoError(t, err)
	assert.NotNil(t, tp)
	assert.True(t, tp.Capabilities().MutatesData)
}

func TestCreateTestLogsProcessor(t *testing.T) {
	cfg := &Config{}

	tp, err := createLogsProcessor(t.Context(), processortest.NewNopSettings(metadata.Type), cfg, consumertest.NewNop())
	assert.NoError(t, err)
	assert.NotNil(t, tp)
	assert.True(t, tp.Capabilities().MutatesData)
}

func TestCreateTestMetricsProcessor(t *testing.T) {
	cfg := &Config{}

	tp, err := createMetricsProcessor(t.Context(), processortest.NewNopSettings(metadata.Type), cfg, consumertest.NewNop())
	assert.NoError(t, err)
	assert.NotNil(t, tp)
	assert.True(t, tp.Capabilities().MutatesData)
}

func TestFactoryRejectsInvalidConfig(t *testing.T) {
	factory := NewFactory()
	settings := processortest.NewNopSettings(metadata.Type)
	next := consumertest.NewNop()
	cfg := &struct{}{}

	traces, err := factory.CreateTraces(t.Context(), settings, cfg, next)
	require.ErrorContains(t, err, "redaction processor requires a non-nil *Config")
	require.Nil(t, traces)

	logs, err := factory.CreateLogs(t.Context(), settings, cfg, next)
	require.ErrorContains(t, err, "redaction processor requires a non-nil *Config")
	require.Nil(t, logs)

	metrics, err := factory.CreateMetrics(t.Context(), settings, cfg, next)
	require.ErrorContains(t, err, "redaction processor requires a non-nil *Config")
	require.Nil(t, metrics)
}
